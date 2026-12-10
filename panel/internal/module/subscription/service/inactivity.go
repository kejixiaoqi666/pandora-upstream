package service

// 订阅不活跃暂停（用户 2026-12-08 定）：后台开启后，判定窗口（缺省 15 天）内节点流量低于门槛（缺省 100MB）的订阅暂停拉取。
// 暂停只挡订阅拉取（回提示节点），到期照走、名单不动；拉订阅本身不算用量。
//   - 来源：system 巡检、reseller 分销商手动、admin 后台手动。系统暂停用户可在用户端自助恢复；手动暂停只能由同来源或后台恢复。
//   - 豁免：管理员订阅天然豁免；每份订阅可在后台设「豁免」（如测试订阅），只有后台能改。
//   - 宽限：判定起点 = coalesce(inactivity_from, created_at)，恢复、续费、延期、换套餐（含后台）、后台把到期延后、
//     分销首次激活时重置为当下；满一个窗口才判。
//   - 预告：用量不足先发一次预告（inactivity_warned_at），预告满 warnLead 且满窗口才暂停：刚开启开关时不会不打招呼直接停一批人。
//     预告后又用起来（或改成豁免）清掉预告并把起点重置为当下：起点是通知去重键里的轮次，下次再不用时是新的一轮、照常预告。

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"go.uber.org/zap"
)

// InactivityPolicy 是不活跃暂停策略（handler 经它引用，不直接依赖 settings）。
type InactivityPolicy = settingssvc.InactivityPause

// 暂停来源（与迁移 00222 的 CHECK 一致）。
const (
	PausedBySystem   = "system"
	PausedByReseller = "reseller"
	PausedByAdmin    = "admin"
)

// 审计动作。
const (
	ActionPaused           = "subscription.paused"
	ActionResumed          = "subscription.resumed"
	ActionInactivityExempt = "subscription.inactivity_exempt_changed"
)

const (
	// inactivityWarnLead 是预告到暂停至少隔多久；预告也在判定窗口结束前这么久开始发。
	inactivityWarnLead = 3 * 24 * time.Hour
	inactivityPage     = 500
)

// ErrNotPaused 是要恢复的订阅没有暂停，或暂停来源不允许这个人恢复。
var ErrNotPaused = errs.Newf(errs.Conflict, "这份订阅没有暂停，或需要联系服务商恢复")

// InactivitySettings 是 settings 的不活跃暂停策略读写面；*settingssvc.Service 直接满足。
type InactivitySettings interface {
	InactivityPause(ctx context.Context) (settingssvc.InactivityPause, error)
	SetInactivityPause(ctx context.Context, p settingssvc.InactivityPause) (bool, error)
}

// InactivityUsage 由 usage 实现（app 装配适配器）：[from, to) 的订阅节点流量合计（上下行），没有流量的不在结果里；
// covered=false 是流量数据没覆盖整个窗口（被保留期清掉了或还没攒够），这时结果不能当作依据。
type InactivityUsage interface {
	SubscriptionTraffic(ctx context.Context, from, to time.Time) (traffic map[uuid.UUID]int64, covered bool, err error)
}

// InactivityNotifier 由 notify 实现（app 装配适配器）：在调用方事务里给属主写预告或暂停通知。
type InactivityNotifier interface {
	Inactivity(ctx context.Context, n InactivityNotice) error
}

// InactivityNotice 是一次预告或暂停通知的内容。
type InactivityNotice struct {
	UserID, SubscriptionID, PlanID uuid.UUID
	Label                          string
	Paused                         bool
	DaysLeft                       int
	Round                          int64 // 判定起点的 Unix 秒：恢复后重新计时就是新的一轮
}

// UseInactivity 只在启动装配时调用（不并发安全）。
func (s *Service) UseInactivity(st InactivitySettings, u InactivityUsage, n InactivityNotifier) {
	s.inactSettings, s.inactUsage, s.inactNotifier = st, u, n
}

// pausedNotice 是暂停提示节点的名字：零售去用户端恢复；分销找卖给他的人；手动暂停的不提自助恢复。
func pausedNotice(by string, reseller bool) string {
	switch {
	case reseller:
		return "订阅已暂停，请联系服务商恢复"
	case by == PausedBySystem:
		return "订阅因长期未使用已暂停，请登录用户端恢复"
	default:
		return "订阅已暂停，请联系客服恢复"
	}
}

// InactivityStats 是一轮巡检的结果。
type InactivityStats struct {
	Checked, Warned, Paused int
}

// RunInactivityPause 跑一轮不活跃巡检（任务 subscription:inactivity_pause，每小时）。开关关着什么都不做。
// 每份订阅的暂停在自己的事务里做，单份失败只记日志、不影响其余。
func (s *Service) RunInactivityPause(ctx context.Context) (InactivityStats, error) {
	var st InactivityStats
	if s.inactSettings == nil || s.inactUsage == nil {
		return st, nil
	}
	p, err := s.inactSettings.InactivityPause(ctx)
	if err != nil || !p.Enabled {
		return st, err
	}
	now := s.clock()
	window := time.Duration(p.Days) * 24 * time.Hour
	cutoff, warnBefore := now.Add(-window), now.Add(-window+inactivityWarnLead)
	traffic, covered, err := s.inactUsage.SubscriptionTraffic(ctx, cutoff, now)
	if err != nil {
		return st, err
	}
	if !covered {
		// 缺的那段当成 0 会把正在用的人停掉：这一轮不预告、不暂停，等数据攒够或把流量保留期调到不短于判定天数
		plog.From(ctx).Warn("流量数据没覆盖不活跃判定窗口，本轮跳过（检查「数据保留」里按订阅流量的天数）", zap.Int("days", p.Days))
		return st, nil
	}
	admins, err := s.adminSet(ctx)
	if err != nil {
		return st, err
	}
	threshold := p.ThresholdBytes()
	after := uuid.Nil
	for {
		page, err := s.repo.InactivityCandidates(ctx, now, warnBefore, after, inactivityPage)
		if err != nil {
			return st, subErr(err)
		}
		for _, c := range page {
			after = c.ID
			if admins[c.UserID] {
				continue
			}
			st.Checked++
			if traffic[c.ID] >= threshold {
				if c.WarnedAt != nil {
					// 预告后又用起来了：清掉预告、开新一轮，下次再不用时重新预告
					if err := s.repo.ClearInactivityWarned(ctx, c.ID, now); err != nil {
						return st, subErr(err)
					}
				}
				continue
			}
			switch {
			case c.WarnedAt == nil:
				daysLeft := int(c.From.Add(window).Sub(now).Hours()/24 + 0.999)
				if daysLeft < int(inactivityWarnLead.Hours()/24) {
					daysLeft = int(inactivityWarnLead.Hours() / 24)
				}
				ok, err := s.warnInactive(ctx, c, daysLeft, now)
				if err != nil {
					plog.From(ctx).Warn("不活跃预告失败", zap.String("subscription_id", c.ID.String()), zap.Error(err))
					continue
				}
				if ok {
					st.Warned++
				}
			case now.Sub(*c.WarnedAt) >= inactivityWarnLead && !c.From.After(cutoff):
				ok, err := s.pauseInactive(ctx, c, traffic[c.ID], p, now, cutoff)
				if err != nil {
					plog.From(ctx).Warn("不活跃暂停失败", zap.String("subscription_id", c.ID.String()), zap.Error(err))
					continue
				}
				if ok {
					st.Paused++
				}
			}
		}
		if len(page) < inactivityPage {
			return st, nil
		}
	}
}

// warnInactive 在一个事务里记预告并写通知（分销订阅只记不发）。
func (s *Service) warnInactive(ctx context.Context, c repo.InactivityCandidate, daysLeft int, now time.Time) (bool, error) {
	var ok bool
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		var err error
		if ok, err = s.repo.MarkInactivityWarned(ctx, c.ID, now); err != nil || !ok {
			return subErr(err)
		}
		return s.notifyInactivity(ctx, c, false, daysLeft)
	})
	return ok, err
}

// pauseInactive 在一个事务里暂停（system）、写审计与通知。并发的续费、恢复、改豁免会让条件更新落空，那就不停。
func (s *Service) pauseInactive(ctx context.Context, c repo.InactivityCandidate, used int64, p settingssvc.InactivityPause, now, cutoff time.Time) (bool, error) {
	var ok bool
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		var err error
		if ok, err = s.repo.PauseSubscription(ctx, c.ID, PausedBySystem, now, &cutoff); err != nil || !ok {
			return subErr(err)
		}
		if err := s.writeAudit(ctx, ActionPaused, c.ID, map[string]any{
			"user_id": c.UserID.String(), "by": PausedBySystem,
			"used_bytes": used, "days": p.Days, "threshold_mb": p.ThresholdMB,
		}); err != nil {
			return err
		}
		return s.notifyInactivity(ctx, c, true, 0)
	})
	return ok, err
}

// notifyInactivity 给零售订阅的属主写通知；分销订阅不发（客户不是这个账号，分销商在分销中心看）。
func (s *Service) notifyInactivity(ctx context.Context, c repo.InactivityCandidate, paused bool, daysLeft int) error {
	if c.Reseller || s.inactNotifier == nil {
		return nil
	}
	label := ""
	if c.Label != nil {
		label = *c.Label
	}
	return s.inactNotifier.Inactivity(ctx, InactivityNotice{
		UserID: c.UserID, SubscriptionID: c.ID, PlanID: c.PlanID, Label: label,
		Paused: paused, DaysLeft: daysLeft, Round: c.From.Unix(),
	})
}

// adminSet 是管理员名单（管理员订阅天然豁免）。
func (s *Service) adminSet(ctx context.Context) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if s.admins == nil {
		return out, nil
	}
	ids, err := s.admins.AdminIDs(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// InactivityView 是后台设置页要的：当前策略与「按这份策略，现在用量不足、满窗口的订阅有多少」。
type InactivityView struct {
	Policy settingssvc.InactivityPause
	// WouldPause 是按 Policy 现在满窗口且用量不足的订阅数（不含管理员、豁免、已暂停）；开启后它们先收预告，满 3 天才暂停
	WouldPause int
}

// InactivityPreview 按给定策略（nil = 当前存的）算预览。
func (s *Service) InactivityPreview(ctx context.Context, p *settingssvc.InactivityPause) (InactivityView, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return InactivityView{}, err
	}
	if s.inactSettings == nil || s.inactUsage == nil {
		return InactivityView{}, errs.Wrap(errs.Internal, fmt.Errorf("subscription: 不活跃暂停端口未装配"))
	}
	if p == nil {
		cur, err := s.inactSettings.InactivityPause(ctx)
		if err != nil {
			return InactivityView{}, err
		}
		p = &cur
	} else if err := settingssvc.ValidateInactivityPause(*p); err != nil {
		return InactivityView{}, err
	}
	now := s.clock()
	cutoff := now.Add(-time.Duration(p.Days) * 24 * time.Hour)
	rows, err := s.repo.InactivityCandidateOwners(ctx, now, cutoff)
	if err != nil {
		return InactivityView{}, subErr(err)
	}
	// 预览只是估数：数据没覆盖整个窗口时照样按现有数据算，巡检那边会跳过不停
	traffic, _, err := s.inactUsage.SubscriptionTraffic(ctx, cutoff, now)
	if err != nil {
		return InactivityView{}, err
	}
	admins, err := s.adminSet(ctx)
	if err != nil {
		return InactivityView{}, err
	}
	n := 0
	for _, r := range rows {
		if !admins[r.UserID] && traffic[r.ID] < p.ThresholdBytes() {
			n++
		}
	}
	return InactivityView{Policy: *p, WouldPause: n}, nil
}

// SetInactivityPolicy 保存策略（后台）。
func (s *Service) SetInactivityPolicy(ctx context.Context, p settingssvc.InactivityPause) (bool, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return false, err
	}
	if s.inactSettings == nil {
		return false, errs.Wrap(errs.Internal, fmt.Errorf("subscription: 不活跃暂停端口未装配"))
	}
	return s.inactSettings.SetInactivityPause(ctx, p)
}

// AdminPause 后台手动暂停一份订阅（来源 admin）。已暂停回 Conflict。
func (s *Service) AdminPause(ctx context.Context, id uuid.UUID) error {
	if _, err := adminPrincipal(ctx); err != nil {
		return err
	}
	return s.pauseManual(ctx, id, nil, PausedByAdmin)
}

// ResellerPause 分销商暂停自己名下的一份分销订阅（来源 reseller）。
func (s *Service) ResellerPause(ctx context.Context, id, owner uuid.UUID) error {
	return s.pauseManual(ctx, id, &owner, PausedByReseller)
}

// pauseManual 手动暂停：owner 非 nil 时只认他名下的分销订阅。
func (s *Service) pauseManual(ctx context.Context, id uuid.UUID, owner *uuid.UUID, by string) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockForPause(ctx, id, owner)
		if err != nil {
			return err
		}
		if m.PausedAt != nil {
			return errs.Newf(errs.Conflict, "这份订阅已经是暂停状态")
		}
		if m.Status == StatusExpired && m.RenewalClosedAt != nil {
			return ErrAlreadyTerminated
		}
		ok, err := s.repo.PauseSubscription(ctx, m.ID, by, s.clock(), nil)
		if err != nil {
			return subErr(err)
		}
		if !ok {
			return errs.Newf(errs.Conflict, "这份订阅已经是暂停状态")
		}
		return s.writeAudit(ctx, ActionPaused, m.ID, map[string]any{"user_id": m.UserID.String(), "by": by})
	})
}

// lockForPause 锁住要暂停 / 恢复的那一份：owner 为 nil 是后台（任意订阅）；否则只认 owner 名下的分销订阅。
func (s *Service) lockForPause(ctx context.Context, id uuid.UUID, owner *uuid.UUID) (model.Subscription, error) {
	if owner == nil {
		return s.loadSub(ctx, id, nil, repo.ForNoKeyUpdate)
	}
	return s.lockReseller(ctx, id, *owner)
}

// AdminResume 后台恢复一组订阅（任何来源都能恢复），返回实际恢复的个数。
func (s *Service) AdminResume(ctx context.Context, ids []uuid.UUID) (int, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return 0, err
	}
	if len(ids) == 0 || len(ids) > 500 {
		return 0, errs.Invalid(map[string]string{"ids": "一次恢复 1 到 500 份"})
	}
	var n int
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		done, err := s.repo.ResumeSubscriptions(ctx, ids, []string{PausedBySystem, PausedByReseller, PausedByAdmin}, s.clock())
		if err != nil {
			return subErr(err)
		}
		n = len(done)
		for _, id := range done {
			if err := s.writeAudit(ctx, ActionResumed, id, map[string]any{"by": PausedByAdmin}); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// ResellerResume 分销商恢复自己名下的一份分销订阅（系统暂停与分销商暂停都能恢复，后台暂停的不能）。
func (s *Service) ResellerResume(ctx context.Context, id, owner uuid.UUID) error {
	return s.resumeOne(ctx, id, &owner, true, []string{PausedBySystem, PausedByReseller}, PausedByReseller)
}

// MyResume 用户在用户端恢复自己的一份零售订阅：只能恢复系统暂停的。
func (s *Service) MyResume(ctx context.Context, id uuid.UUID) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	return s.resumeOne(ctx, id, &p.UserID, false, []string{PausedBySystem}, "user")
}

// resumeOne 恢复一份：reseller 为真按分销商名下的分销订阅认，否则按属主的零售订阅认。
func (s *Service) resumeOne(ctx context.Context, id uuid.UUID, owner *uuid.UUID, reseller bool, allowed []string, by string) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		var m model.Subscription
		var err error
		if reseller {
			m, err = s.lockReseller(ctx, id, *owner)
		} else {
			m, err = s.lockOwned(ctx, id, owner)
		}
		if err != nil {
			return err
		}
		done, err := s.repo.ResumeSubscriptions(ctx, []uuid.UUID{m.ID}, allowed, s.clock())
		if err != nil {
			return subErr(err)
		}
		if len(done) == 0 {
			return ErrNotPaused
		}
		return s.writeAudit(ctx, ActionResumed, m.ID, map[string]any{"user_id": m.UserID.String(), "by": by})
	})
}

// SetInactivityExempt 后台改一份订阅的豁免；豁免时顺带清掉预告（不再停它）。
func (s *Service) SetInactivityExempt(ctx context.Context, id uuid.UUID, exempt bool) error {
	if _, err := adminPrincipal(ctx); err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.loadSub(ctx, id, nil, repo.ForNoKeyUpdate)
		if err != nil {
			return err
		}
		changed, err := s.repo.SetInactivityExempt(ctx, m.ID, exempt, s.clock())
		if err != nil || !changed {
			return subErr(err)
		}
		if exempt {
			if err := s.repo.ClearInactivityWarned(ctx, m.ID, s.clock()); err != nil {
				return subErr(err)
			}
		}
		return s.writeAudit(ctx, ActionInactivityExempt, m.ID, map[string]any{"user_id": m.UserID.String(), "exempt": exempt})
	})
}

// restartInactivity 续费、延期、换套餐（含后台）、后台把到期延后、分销首次激活后调用（调用方事务里）：解除系统暂停、判定起点从现在重新算。
func (s *Service) restartInactivity(ctx context.Context, id uuid.UUID) error {
	return subErr(s.repo.RestartInactivity(ctx, id, s.clock()))
}

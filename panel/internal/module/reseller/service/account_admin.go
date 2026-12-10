package service

// 分销商管挂靠账号（用户 12-04 第二轮定）：看详情（账号状态、口令、登录设备、拉取记录，用来查有没有被共用滥用）、
// 改口令（自设或重新随机）、踢下线；分销订阅到期满 30 天没续，系统关闭订阅并注销挂靠账号（先记审计再删）。

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	authsvc "github.com/aegispanel/aegis/internal/module/auth/service"
	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const (
	// ActionAccountExpired 是分销订阅到期满宽限期、系统即将注销挂靠账号（注销前先记这一条，留下邮箱与订阅）。
	ActionAccountExpired = "reseller.account_expired"
	// ActionAccountSessionsRevoked 是分销商把挂靠账号踢下线。
	ActionAccountSessionsRevoked = "reseller.account_sessions_revoked"
	// ExpiredGrace 是分销订阅到期后保留多久，过了没续就注销挂靠账号。
	ExpiredGrace = 30 * 24 * time.Hour
	// sweepBatch 是清理一页取几份；sweepPages 是一次清理最多翻几页（一次最多处理 sweepBatch*sweepPages 份）。
	sweepBatch = 200
	sweepPages = 10
)

var errNoAccount = errs.Newf(errs.Conflict, "这份订阅还没有账号，先点「补建账号」")

// Sessions 是挂靠账号的登录会话读写面；*authsvc.Service 直接满足。
type Sessions interface {
	SessionsOf(ctx context.Context, userID uuid.UUID) ([]authsvc.SessionInfo, error)
	RevokeUser(ctx context.Context, userID uuid.UUID, exceptSessionID string) error
}

// UseSessions 装配会话端口（auth 在 app 里先于 reseller 建好）。
func (s *Service) UseSessions(x Sessions) { s.sessions = x }

// AccountDetail 是分销中心详情弹窗里的挂靠账号部分。
type AccountDetail struct {
	ID          uuid.UUID
	Email       string
	Status      string
	LastLoginAt *time.Time
	// Password 为空串 = 客户已改密（或账号已注销）
	Password string
	Sessions []authsvc.SessionInfo
}

// Detail 是一份分销订阅的详情：用量摘要、挂靠账号、最近拉取与 7 天内不同来源数。
type Detail struct {
	Usage     subsvc.UsageDigest
	Account   *AccountDetail
	Fetches   []subsvc.ResellerFetch
	Sources7d int
}

// accountOf 核对 subID 是 owner 名下的分销订阅并取挂靠账号；没挂回 errNoAccount。
func (s *Service) accountOf(ctx context.Context, owner, subID uuid.UUID) (uuid.UUID, error) {
	id, ok, err := s.subs.ResellerAccountOf(ctx, owner, subID)
	if err != nil {
		return uuid.Nil, err
	}
	if !ok {
		return uuid.Nil, errNoAccount
	}
	return id, nil
}

// SubscriptionDetail 是分销中心详情（暂停中的分销商也能看）。
func (s *Service) SubscriptionDetail(ctx context.Context, subID uuid.UUID) (Detail, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return Detail{}, err
	}
	usage, err := s.subs.ResellerUsage(ctx, p.UserID, subID)
	if err != nil {
		return Detail{}, err
	}
	out := Detail{Usage: usage}
	if out.Fetches, out.Sources7d, err = s.subs.ResellerFetchDetail(ctx, p.UserID, subID); err != nil {
		return Detail{}, err
	}
	accID, ok, err := s.subs.ResellerAccountOf(ctx, p.UserID, subID)
	if err != nil || !ok {
		return out, err
	}
	infos, err := s.users.ResellerAccountInfos(ctx, []uuid.UUID{accID})
	if err != nil {
		return Detail{}, err
	}
	emails, err := s.users.Emails(ctx, []uuid.UUID{accID})
	if err != nil {
		return Detail{}, err
	}
	info := infos[accID]
	acc := &AccountDetail{ID: accID, Email: emails[accID], Status: info.Status, LastLoginAt: info.LastLoginAt, Password: info.Password, Sessions: []authsvc.SessionInfo{}}
	if s.sessions != nil && info.Status != identitysvc.StatusDeleted {
		if acc.Sessions, err = s.sessions.SessionsOf(ctx, accID); err != nil {
			return Detail{}, err
		}
	}
	out.Account = acc
	return out, nil
}

// AccountPasswords 批量取挂靠账号给分销商看的口令（列表与导出用）；调用方给的都是他名下列表里出来的账号。
func (s *Service) AccountPasswords(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]identitysvc.ResellerAccountInfo, error) {
	return s.users.ResellerAccountInfos(ctx, ids)
}

// SetAccountPassword 给自己名下一份分销订阅的挂靠账号改口令（password 空 = 重新随机），踢掉它的全部登录，返回新口令。
func (s *Service) SetAccountPassword(ctx context.Context, subID uuid.UUID, password string) (string, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return "", err
	}
	accID, err := s.accountOf(ctx, p.UserID, subID)
	if err != nil {
		return "", err
	}
	return s.users.SetResellerAccountPassword(ctx, p.UserID, accID, password)
}

// RevokeAccountSessions 把自己名下一份分销订阅的挂靠账号踢下线（全部登录失效，口令不变）。
func (s *Service) RevokeAccountSessions(ctx context.Context, subID uuid.UUID) error {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return err
	}
	accID, err := s.accountOf(ctx, p.UserID, subID)
	if err != nil {
		return err
	}
	if s.sessions == nil {
		return errs.New(errs.Unavailable)
	}
	if err := s.sessions.RevokeUser(ctx, accID, ""); err != nil {
		return err
	}
	return s.writeAudit(ctx, ActionAccountSessionsRevoked, resourceUser, accID, map[string]any{"reseller_id": p.UserID.String(), "subscription_id": subID.String()})
}

// SweepReport 是一次到期清理的结果。
type SweepReport struct {
	Due    int // 到期满宽限期、账号还在的份数
	Purged int // 关闭订阅并注销了账号的
	Failed int
	Rows   []subsvc.ResellerExpiredRow
}

// SweepExpiredAccounts 关闭到期满 30 天没续的分销订阅并注销挂靠账号（定时任务与后台命令用，以系统身份）：
// 每份一个事务：关订阅、记审计（邮箱、订阅、到期时间）、注销账号，注销被拒（账号有余额、佣金等）就整份回滚，订阅照旧开着。
// 一份出错记日志接着下一份；dryRun 只列不动。
func (s *Service) SweepExpiredAccounts(ctx context.Context, dryRun bool) (SweepReport, error) {
	// 按页往后翻：注销不掉的留在原处，下一页从它后面接着取，不会让排在前面的 200 份一直挡住后面的
	before := s.clock().Add(-ExpiredGrace)
	rep := SweepReport{Rows: []subsvc.ResellerExpiredRow{}}
	log := plog.From(ctx)
	var after *subsvc.ResellerExpiredRow
	for page := 0; page < sweepPages; page++ {
		rows, err := s.subs.ResellerExpiredAccounts(ctx, before, after, sweepBatch)
		if err != nil {
			if page == 0 {
				return SweepReport{}, err
			}
			log.Warn("分销到期清理翻页失败", zap.Int("page", page), zap.Error(err))
			break
		}
		rep.Due += len(rows)
		rep.Rows = append(rep.Rows, rows...)
		if !dryRun {
			for _, r := range rows {
				purged, err := s.sweepOne(ctx, r)
				if err != nil {
					rep.Failed++
					log.Warn("分销到期清理失败", zap.String("subscription_id", r.ID.String()), zap.String("account_id", r.AccountUserID.String()), zap.Error(err))
					continue
				}
				if purged {
					rep.Purged++
				}
			}
		}
		if len(rows) < sweepBatch {
			break
		}
		last := rows[len(rows)-1]
		after = &last
	}
	return rep, nil
}

// sweepOne 在一个事务里关闭一份分销订阅并注销它的挂靠账号。锁序：订阅行（ResellerCloseExpired）→ 挂靠账号的用户行
// （注销开头），之后按注销自己的锁序走；挂靠账号自己名下的订阅、订单与这份分销订阅无关（分销订阅记在分销商名下）。
// 注销失败整个事务回滚，不留下「订阅已关、账号没注销」：下一次清理还会选到它，照样再试。
// 订阅刚被续上、或并发 worker 已注销该账号时返回 purged=false，不重复写审计。
func (s *Service) sweepOne(ctx context.Context, r subsvc.ResellerExpiredRow) (bool, error) {
	var purged bool
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		closed, err := s.subs.ResellerCloseExpired(ctx, r.ID, r.Owner)
		if err != nil {
			return err
		}
		if !closed {
			return nil // 刚被续上了，账号留着
		}
		ok, err := s.users.PurgeResellerAccount(ctx, r.AccountUserID, "分销订阅到期满 30 天未续费，自动注销")
		if err != nil {
			return err
		}
		if !ok {
			return nil // 已被并发清理注销
		}
		if err := s.writeAudit(ctx, ActionAccountExpired, resourceUser, r.AccountUserID, map[string]any{
			"reseller_id":     r.Owner.String(),
			"subscription_id": r.ID.String(),
			"email":           r.AccountEmail,
			"period_end":      r.PeriodEnd,
		}); err != nil {
			return err
		}
		purged = true
		return nil
	})
	return purged, err
}

// ResetReport 是后台命令给老挂靠账号换随机口令的结果。
type ResetReport struct {
	Checked int
	Reset   int
	Failed  int
}

// ResetDefaultPasswords 给全部分销商名下、口令还是旧规则（= 邮箱）的挂靠账号换随机口令；客户自己改过的不动。dryRun 只数账号。
func (s *Service) ResetDefaultPasswords(ctx context.Context, dryRun bool) (ResetReport, error) {
	owners, err := s.repo.AllResellerIDs(ctx)
	if err != nil {
		return ResetReport{}, err
	}
	var rep ResetReport
	log := plog.From(ctx)
	for _, owner := range owners {
		for offset := 0; ; offset += subsvc.ResellerPageMax {
			page, err := s.subs.ResellerSubscriptions(ctx, owner, subsvc.ResellerFilter{Limit: subsvc.ResellerPageMax, Offset: offset})
			if err != nil {
				return rep, err
			}
			for _, it := range page.Items {
				if it.AccountID == nil {
					continue
				}
				rep.Checked++
				if dryRun {
					continue
				}
				ok, err := s.users.ResetDefaultResellerPassword(ctx, owner, *it.AccountID)
				if err != nil {
					rep.Failed++
					log.Warn("挂靠账号换口令失败", zap.String("account_id", it.AccountID.String()), zap.Error(err))
					continue
				}
				if ok {
					rep.Reset++
				}
			}
			if len(page.Items) < subsvc.ResellerPageMax {
				break
			}
		}
	}
	return rep, nil
}

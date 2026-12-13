package service

// 分销订阅（批 9，2026-11-13 用户定）：分销商在「分销中心」批量开、转卖给自己的客户。
//
//   - 开出来是待激活（activation_pending）：周期与配额窗口先按开通时刻占位，客户第一次用订阅客户端拉取时整体平移到那一刻
//     （「客户第一次用链接才开始算」）。待激活期间不进节点名单、不参与到期扫描与配额滚动，状态口径算生效（StateAt）。
//   - 不让客户找到我们：链接只出在分销专用的订阅域名组，App 里的配置名是分销商的品牌名，没有导入页、没有续费页，
//     不发任何到期、过期、召回通知。
//   - 用户端「我的套餐」、零售下单、礼品卡都碰不到它：按属主取订阅（loadSub 传 owner）时分销订阅当作不存在，
//     只经本文件的分销入口与后台改。

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// ResellerBrands 给分销订阅取分销商自己的设置（reseller 模块实现，app 装配）：Brand 是拉取时用的品牌名与自定义线路，
// ImportBrand 是导入页上的 TG 群链接、品牌简介与介绍。没设回零值。
type ResellerBrands interface {
	Brand(ctx context.Context, userID uuid.UUID) (ResellerBrand, error)
	ImportBrand(ctx context.Context, userID uuid.UUID) (ResellerImportBrand, error)
}

// ResellerImportBrand 是分销导入页上分销商自己填的内容；分销商暂停时全空（公开页不再露他的内容）。
type ResellerImportBrand struct {
	TelegramURL string
	Tagline     string
	Intro       string
}

// ResellerBrand 是分销商的品牌设置：Name 是 App 里的配置名（空 = 用套餐名），CustomLines 是订阅里多出的占位节点名
// （排在剩余流量、到期这些信息节点后面，只显示名字、连不上；分销商暂停时为空）。
type ResellerBrand struct {
	Name        string
	CustomLines []string
}

// UseResellerBrands 只在启动装配时调用（不并发安全）。
func (s *Service) UseResellerBrands(b ResellerBrands) { s.brands = b }

// resellerFallbackName 是分销商没设品牌名、套餐名也读不到时的配置名：不能回落到站点名。
const resellerFallbackName = "订阅"

// resellerProfileName 是分销订阅的配置名：分销商品牌名，没设用套餐名。备注名是分销商自己记的（常是客户的订单号），不给客户看。
func resellerProfileName(brand, plan string) string {
	if b := strings.TrimSpace(brand); b != "" {
		return b
	}
	if p := strings.TrimSpace(plan); p != "" {
		return p
	}
	return resellerFallbackName
}

// linkPreviewBots 是聊天软件抓链接预览的 UA 片段（小写）：分销商把链接发给客户时它们会先拉一次，不能算客户第一次使用。
var linkPreviewBots = []string{
	"telegrambot", "whatsapp", "facebookexternalhit", "facebot", "slackbot", "discordbot", "twitterbot",
	"linkedinbot", "skypeuripreview", "applebot", "googlebot", "bingbot", "micromessenger", "qq/", "dingtalk", "lark",
}

// countsAsFirstUse 判断这次拉取算不算客户第一次使用：认得出的订阅客户端都算；认不出的（family = other）里，
// 浏览器（UA 以 Mozilla/ 开头）与链接预览机器人不算，其余（curl、自写脚本等）算。
func countsAsFirstUse(ua, family string) bool {
	low := strings.ToLower(ua)
	for _, bot := range linkPreviewBots {
		if strings.Contains(low, bot) {
			return false
		}
	}
	if family == "other" && strings.HasPrefix(ua, "Mozilla/") {
		return false
	}
	return true
}

// firstUse 是一次激活的结果：周期整体平移了 Shift，新的期末是 PeriodEnd。没激活（已被并发的请求激活）时 Shift 为 0。
type firstUse struct {
	Shift     time.Duration
	PeriodEnd time.Time
}

// activateOnFirstUse 把一份待激活的分销订阅转为开始计时：订阅周期与全部配额窗口按「现在 − 占位起点」整体平移，
// 清掉待激活标记，写 first_use 事件，提交后通知名单（节点开始收它）。并发的第一次拉取在锁上排队，后到的看到已激活就什么都不做。
// 平移而不是按套餐重算：待激活期间续过费的，客户拿到的仍是完整的几期。
func (s *Service) activateOnFirstUse(ctx context.Context, subID uuid.UUID) (firstUse, error) {
	var out firstUse
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockOwned(ctx, subID, nil)
		if err != nil {
			return err
		}
		out.PeriodEnd = m.CurrentPeriodEnd
		if !m.ActivationPending {
			return nil
		}
		now := s.clock().UTC().Truncate(time.Microsecond)
		shift := now.Sub(m.CurrentPeriodStart)
		if shift < 0 {
			shift = 0
		}
		end := m.CurrentPeriodEnd.Add(shift)
		ok, err := s.repo.UpdateSubscription(ctx, m.ID, StatusActive, map[string]any{
			"current_period_start": m.CurrentPeriodStart.Add(shift),
			"current_period_end":   end,
			"activation_pending":   false,
		})
		if err != nil {
			return subErr(err)
		}
		if !ok {
			return ErrStateChanged
		}
		if err := s.shiftQuotaWindows(ctx, m.ID, shift); err != nil {
			return err
		}
		// 客户从这一刻才开始用：不活跃判定也从这里算，否则压过库存的一激活就按开通时刻判、马上被预告
		if err := s.restartInactivity(ctx, m.ID); err != nil {
			return err
		}
		from := StatusActive
		if err := s.writeEvent(ctx, m.ID, EventFirstUse, &from, StatusActive, Actor{Kind: ActorSystem}, nil, map[string]any{
			"shift_seconds": int64(shift / time.Second),
			"period_start":  m.CurrentPeriodStart.Add(shift),
			"period_end":    end,
		}); err != nil {
			return err
		}
		s.rtChanged(ctx, tableSubscriptions, realtime.OpUpdate, m.ID, m.UserID)
		s.notifyRoster(ctx, m.ID)
		out = firstUse{Shift: shift, PeriodEnd: end}
		return nil
	})
	return out, err
}

// shiftQuotaWindows 把一份订阅的全部配额窗口平移 shift（行先加锁，与扣量同序）。待激活的订阅没被服务过，已用量都是 0，不动。
func (s *Service) shiftQuotaWindows(ctx context.Context, subID uuid.UUID, shift time.Duration) error {
	if shift == 0 {
		return nil
	}
	rows, err := s.repo.QuotasBySubscriptions(ctx, []uuid.UUID{subID}, true)
	if err != nil {
		return subErr(err)
	}
	for _, q := range rows {
		cols := map[string]any{"period_start": q.PeriodStart.Add(shift)}
		if q.PeriodEnd != nil {
			cols["period_end"] = q.PeriodEnd.Add(shift)
		}
		if err := s.repo.UpdateQuota(ctx, q.ID, cols); err != nil {
			return subErr(err)
		}
	}
	return nil
}

const (
	// ActionDestroyedByReseller 是分销商在分销中心销毁一份分销订阅的审计动作。
	ActionDestroyedByReseller = "subscription.destroyed_by_reseller"
	// RevokedResellerDestroyed 是分销销毁时吊销凭据的原因。
	RevokedResellerDestroyed = "reseller_destroyed"
)

// LockReseller 在 ctx 的事务里锁住 owner 名下的一份分销订阅并返回（order 在分销续费、销毁退款的事务里先锁它，锁序：订阅 → 账务科目）。
// 不存在、不是他的、不是分销订阅都回 ErrNotFound。必须在事务里调用。
func (s *Service) LockReseller(ctx context.Context, id, owner uuid.UUID) (Subscription, error) {
	m, err := s.lockReseller(ctx, id, owner)
	if err != nil {
		return Subscription{}, err
	}
	return toSubscription(m), nil
}

// ResellerDestroy 销毁 owner 名下的一份分销订阅：与后台终止同样停掉（截到现在、关窗、吊销链接、通知名单），写审计。
// 退款由 order 在同一事务里按销毁前的剩余价值记账（它先调 LockReseller 算好钱再调这里）。已销毁过的回 ErrAlreadyTerminated。
func (s *Service) ResellerDestroy(ctx context.Context, id, owner uuid.UUID, actor Actor) error {
	if err := validateActor(actor); err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockReseller(ctx, id, owner)
		if err != nil {
			return err
		}
		if m.Status == StatusExpired && m.RenewalClosedAt != nil {
			return ErrAlreadyTerminated
		}
		wasActive, revoked, unbound, err := s.terminateLocked(ctx, m, actor, RevokedResellerDestroyed)
		if err != nil {
			return err
		}
		return s.writeAudit(ctx, ActionDestroyedByReseller, m.ID, map[string]any{
			"user_id":             m.UserID.String(),
			"was_active":          wasActive,
			"was_pending":         m.ActivationPending,
			"revoked_credentials": revoked,
			"unbound_node_grants": unbound,
		})
	})
}

// lockReseller 在 ctx 的事务里锁住 owner 名下的一份分销订阅；不存在、不是他的、不是分销订阅都回 ErrNotFound。
func (s *Service) lockReseller(ctx context.Context, id, owner uuid.UUID) (model.Subscription, error) {
	m, err := s.loadSub(ctx, id, nil, repo.ForNoKeyUpdate)
	if err != nil {
		return model.Subscription{}, err
	}
	// 礼品卡的那份归兑换的客户：分销商原有的入口（续、销毁、换链接、暂停、恢复、到期关闭）都碰不到
	if m.UserID != owner || !m.Reseller || m.GiftCard {
		return model.Subscription{}, ErrNotFound
	}
	return m, nil
}

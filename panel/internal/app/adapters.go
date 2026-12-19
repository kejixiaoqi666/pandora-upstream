package app

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	authsvc "github.com/aegispanel/aegis/internal/module/auth/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	commissionsvc "github.com/aegispanel/aegis/internal/module/commission/service"
	contentsvc "github.com/aegispanel/aegis/internal/module/content/service"
	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	promosvc "github.com/aegispanel/aegis/internal/module/promo/service"
	reportsvc "github.com/aegispanel/aegis/internal/module/report/service"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	supportsvc "github.com/aegispanel/aegis/internal/module/support/service"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/geoip"
	"github.com/aegispanel/aegis/internal/pkg/qqwry"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/redisx"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
)

// promoCatalog 把 catalog 的套餐批量读取适配成 promo 要的 CatalogReader。
type promoCatalog struct{ c *catalogsvc.Service }

var _ promosvc.CatalogReader = promoCatalog{}

// MissingPlans 返回 ids 里不存在的套餐（已下架、已归档的也算存在）。
func (a promoCatalog) MissingPlans(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, error) {
	found, err := a.c.PlansByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	missing := []uuid.UUID{}
	for _, id := range ids {
		if _, ok := found[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

// opsOrderAdapter 把 order 的订单统计适配成 identity 要的 OpsOrders。
type opsOrderAdapter struct{ s *ordersvc.Service }

var _ identitysvc.OpsOrders = opsOrderAdapter{}

func (a opsOrderAdapter) UserOrderStats(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]identitysvc.OrderStat, error) {
	stats, err := a.s.UserOrderStats(ctx, userIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]identitysvc.OrderStat, len(stats))
	for id, st := range stats {
		out[id] = identitysvc.OrderStat{
			Orders: st.Orders,
			Paid:   st.Paid,
		}
	}
	return out, nil
}

// UserIDsByPaid 包 order 的实付区间圈人（用户列表的「累计付款」筛选）。
func (a opsOrderAdapter) UserIDsByPaid(ctx context.Context, lo, hi *decimal.Decimal) ([]uuid.UUID, bool, error) {
	return a.s.UserIDsByPaid(ctx, lo, hi)
}

// RecentOrders 包 order 的后台订单列表（按用户筛、取前 limit 单），给 identity 用户详情的最近订单。
func (a opsOrderAdapter) RecentOrders(ctx context.Context, userID uuid.UUID, limit int) ([]identitysvc.AdminOrderRow, error) {
	list, err := a.s.AdminOrders(ctx, ordersvc.ListFilter{UserID: &userID, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]identitysvc.AdminOrderRow, 0, len(list.Orders))
	for _, v := range list.Orders {
		row := identitysvc.AdminOrderRow{
			ID:             v.ID,
			OrderNo:        v.OrderNo,
			UserEmail:      v.UserEmail,
			Kind:           v.Kind,
			Status:         v.Status,
			Total:          v.Total,
			Payable:        v.Payable,
			Paid:           v.Paid,
			BalanceApplied: v.BalanceApplied,
			CreatedAt:      v.CreatedAt,
			PaidAt:         v.PaidAt,
			ProviderCode:   v.ProviderCode,
			ProviderName:   v.ProviderName,
			Method:         v.Method,
			ItemCount:      v.ItemCount,
			Manual:         v.Manual,
			Source:         v.Source,
			SourceDetail:   v.SourceDetail,
		}
		if v.PlanName != nil {
			row.PlanName = *v.PlanName
		}
		if v.Interval != nil {
			row.Interval = *v.Interval
		}
		if v.IntervalCount != nil {
			row.IntervalCount = *v.IntervalCount
		}
		out = append(out, row)
	}
	return out, nil
}

// opsWalletAdapter 把 ledger 的余额批量查询适配成 identity 后台用户列表/详情用的 OpsWallets。
type opsWalletAdapter struct{ l *ledgersvc.Service }

var _ identitysvc.OpsWallets = opsWalletAdapter{}

func (a opsWalletAdapter) UserBalances(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	return a.l.Balances(ctx, userIDs)
}

func (a opsWalletAdapter) HeldBalances(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	return a.l.HeldBalances(ctx, userIDs)
}

func (a opsWalletAdapter) UserIDsByBalance(ctx context.Context, lo, hi *decimal.Decimal) ([]uuid.UUID, bool, error) {
	return a.l.UserIDsByBalance(ctx, lo, hi)
}

// groupUsageAdapter 组合 catalog、promo、node 的组引用统计，供 identity 后台用户组列表 OpsGroupUsage。
type groupUsageAdapter struct {
	catalog *catalogsvc.Service
	promo   *promosvc.Service
	node    *nodesvc.Service
}

var _ identitysvc.OpsGroupUsage = groupUsageAdapter{}

func (a groupUsageAdapter) GroupUsage(ctx context.Context) (map[uuid.UUID]identitysvc.GroupUsage, error) {
	refs, err := a.catalog.GroupRefCounts(ctx)
	if err != nil {
		return nil, err
	}
	coupons, err := a.promo.CouponCountsByGroup(ctx)
	if err != nil {
		return nil, err
	}
	pools, err := a.node.ExclusivePoolsByGroup(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]identitysvc.GroupUsage)
	for id, rc := range refs {
		u := out[id]
		u.Plans = rc.Plans
		out[id] = u
	}
	for id, n := range coupons {
		u := out[id]
		u.Coupons = n
		out[id] = u
	}
	for id, ps := range pools {
		u := out[id]
		for _, p := range ps {
			u.ExclusivePools = append(u.ExclusivePools, identitysvc.PoolRef{ID: p.ID, Name: p.Name})
		}
		out[id] = u
	}
	return out, nil
}

// supportOrders 让 support 经 order 校验用户端用户关联的订单：MyOrder 按 ctx 里的用户端主体限定本人，
// 不存在或不是本人的回 errs.NotFound。
type supportOrders struct{ o *ordersvc.Service }

// OwnedOrderNo 返回用户端主体名下这张订单的订单号。
func (a supportOrders) OwnedOrderNo(ctx context.Context, orderID uuid.UUID) (string, error) {
	d, err := a.o.MyOrder(ctx, orderID)
	if err != nil {
		return "", err
	}
	return d.Order.OrderNo, nil
}

// supportPlans 让 support 经 subscription 批量取提单人当前生效订阅的套餐名（与订阅的「当前订阅」同一口径）。
type supportPlans struct{ s *subsvc.Service }

// ActivePlanNames 返回当前订阅生效的用户的套餐名；没有生效订阅的用户不在结果里。
func (a supportPlans) ActivePlanNames(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]string, error) {
	sums, err := a.s.SummariesByUsers(ctx, userIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]string, len(sums))
	for id, us := range sums {
		if us.Current == nil || us.Current.State != subsvc.StateLive {
			continue
		}
		// 一人可有多份：只写当前那份会让客服以为他只有这一份
		live := 0
		for _, sum := range us.Subscriptions {
			if sum.State == subsvc.StateLive {
				live++
			}
		}
		name := us.Current.PlanName
		if live > 1 {
			name = fmt.Sprintf("%s 等 %d 份", name, live)
		}
		out[id] = name
	}
	return out, nil
}

// supportReplyNotifier 让 support 经 notify 给提单人写「工单有新回复」；去重键按回复 id，同一条回复只通知一次。
type supportReplyNotifier struct{ n *notifysvc.Service }

// TicketReplied 在调用方事务里写通知。
func (a supportReplyNotifier) TicketReplied(ctx context.Context, n supportsvc.ReplyNotice) error {
	return a.n.NotifyUser(ctx, n.UserID, notifysvc.TemplateTicketReplied,
		map[string]string{"subject": n.Subject}, "ticket-replied:"+n.MessageID.String())
}

var (
	_ supportsvc.Orders        = supportOrders{}
	_ supportsvc.PlanNames     = supportPlans{}
	_ supportsvc.ReplyNotifier = supportReplyNotifier{}
)

// subLinkNotifier 让 subscription 在后台换链接的事务里经 notify 给属主写「链接已更换」（模板 subscription.link_rotated）。
type subLinkNotifier struct{ n *notifysvc.Service }

// LinkRotatedByAdmin 在调用方事务里写通知。
func (a subLinkNotifier) LinkRotatedByAdmin(ctx context.Context, n subsvc.LinkRotatedNotice) error {
	return a.n.NotifyLinkRotated(ctx, notifysvc.LinkRotatedNotice{
		UserID: n.UserID, SubscriptionID: n.SubscriptionID, PlanID: n.PlanID, Label: n.Label, RotatedAt: n.RotatedAt,
	})
}

// orderPendingNotifier 让 order 在后台开待付单的事务里经 notify 给用户写「有一张待付款订单」（模板 order.pending_created）。
type orderPendingNotifier struct{ n *notifysvc.Service }

// ManualPendingCreated 在调用方事务里写通知。
func (a orderPendingNotifier) ManualPendingCreated(ctx context.Context, n ordersvc.PendingNotice) error {
	return a.n.NotifyOrderPending(ctx, notifysvc.PendingOrderNotice{
		UserID: n.UserID, OrderID: n.OrderID, PlanID: n.PlanID, OrderNo: n.OrderNo, Amount: n.Amount, ExpiresAt: n.ExpiresAt,
	})
}

// subInactivityUsage 让 subscription 的不活跃巡检读 usage 的按订阅流量合计（上下行相加）。
type subInactivityUsage struct{ u *usagesvc.Service }

// SubscriptionTraffic 汇总窗口内各订阅的节点流量，并说明数据是否覆盖整个窗口。
func (a subInactivityUsage) SubscriptionTraffic(ctx context.Context, from, to time.Time) (map[uuid.UUID]int64, bool, error) {
	return a.u.SubscriptionTrafficCovering(ctx, from, to)
}

// subInactivityNotifier 让 subscription 在不活跃预告 / 暂停的事务里经 notify 给属主写通知。
type subInactivityNotifier struct{ n *notifysvc.Service }

// Inactivity 在调用方事务里写通知。
func (a subInactivityNotifier) Inactivity(ctx context.Context, n subsvc.InactivityNotice) error {
	return a.n.NotifyInactivity(ctx, notifysvc.InactivityNotice{
		UserID: n.UserID, SubscriptionID: n.SubscriptionID, PlanID: n.PlanID, Label: n.Label,
		Paused: n.Paused, DaysLeft: n.DaysLeft, Round: n.Round,
	})
}

var (
	_ subsvc.InactivityUsage    = subInactivityUsage{}
	_ subsvc.InactivityNotifier = subInactivityNotifier{}
	_ subsvc.InactivitySettings = (*settingssvc.Service)(nil)
)

var (
	_ subsvc.LinkNotifier      = subLinkNotifier{}
	_ ordersvc.PendingNotifier = orderPendingNotifier{}
)

// reportRedis 让 report 的系统状态页探测 Redis 是否可达。
type reportRedis struct{ c *redis.Client }

// Ping 做一次 PING 往返。
func (a reportRedis) Ping(ctx context.Context) error { return redisx.Ping(ctx, a.c) }

var _ reportsvc.Pinger = reportRedis{}

// reportFallbacks 把限流器的降级放行与实时发布器没发出的计数交给系统状态页。
type reportFallbacks struct {
	l *ratelimit.Limiter
	p *realtime.Publisher
}

func (a reportFallbacks) RateLimitFallbacks() (int64, time.Time) { return a.l.Fallbacks() }
func (a reportFallbacks) PublishFailures() (int64, time.Time)    { return a.p.Failures() }

var _ reportsvc.RedisFallbacks = reportFallbacks{}

// commissionVoidAdapter 把 commission 的注销作废适配成 identity 要的 CommissionVoider。
type commissionVoidAdapter struct{ s *commissionsvc.Service }

var _ identitysvc.CommissionVoider = commissionVoidAdapter{}

func (a commissionVoidAdapter) LockForDeletion(ctx context.Context, userID uuid.UUID) error {
	return a.s.LockForDeletion(ctx, userID)
}

func (a commissionVoidAdapter) VoidForDeletedUser(ctx context.Context, userID uuid.UUID) (identitysvc.CommissionVoid, error) {
	r, err := a.s.VoidForDeletedUser(ctx, userID)
	if err != nil {
		return identitysvc.CommissionVoid{}, err
	}
	return identitysvc.CommissionVoid{
		VoidedEntries:       r.VoidedEntries,
		VoidedPending:       r.VoidedPending,
		Forfeited:           r.Forfeited,
		RejectedWithdrawals: r.RejectedWithdrawals,
		RejectedAmount:      r.RejectedAmount,
	}, nil
}

// CheckForSystemDeletion 只有 identity 以系统身份注销（PurgeResellerAccount）时调。
func (a commissionVoidAdapter) CheckForSystemDeletion(ctx context.Context, userID uuid.UUID) error {
	return a.s.CheckForSystemDeletion(ctx, userID)
}

// ---- xb-tg：Telegram 用户命令、管理员群组提醒与在 TG 里回复工单、知识库占位变量 ----

// notifySubscribeLinks 让 notify 的 /sub 经 subscription 取用户的订阅链接：与用户端「订阅链接」同一口径（MyLinks），
// 只要生效中的。MyLinks 按 ctx 里的用户端主体取，这里以该用户的用户端主体调用（webhook 没有登录会话）。
type notifySubscribeLinks struct{ s *subsvc.Service }

// ActiveLinks 返回该用户每份生效订阅当前的订阅链接（按凭据创建时间倒序），没有返回空切片。
func (a notifySubscribeLinks) ActiveLinks(ctx context.Context, userID uuid.UUID) ([]string, error) {
	ctx = authn.With(ctx, authn.Principal{UserID: userID, SessionID: "telegram", Audience: authn.AudiencePublic})
	links, err := a.s.MyLinks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(links))
	for _, l := range links {
		if !l.Expired {
			out = append(out, l.URL)
		}
	}
	return out, nil
}

// notifyBalances 让 notify 的工单提醒经 ledger 批量取用户余额。
type notifyBalances struct{ l *ledgersvc.Service }

// UserBalances 返回余额；没有账户的用户为 0。
func (a notifyBalances) UserBalances(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	return a.l.Balances(ctx, userIDs)
}

// notifyTicketReplier 让 notify 在 Telegram 管理员群组里收到的回复以该管理员身份回复工单：与后台回复走同一个
// support.AgentReply（同样的状态流转、通知提单人、审计，审计 data 带 via=telegram）。
// 后台只读模式（admin.writes 关闭）时与后台接口一样拒绝。
type notifyTicketReplier struct {
	support  *supportsvc.Service
	switches interface {
		SwitchEnabled(ctx context.Context, code string) (bool, error)
	}
}

// ReplyAsAdmin 以 adminID 的后台主体公开回复工单。
func (a notifyTicketReplier) ReplyAsAdmin(ctx context.Context, adminID, ticketID uuid.UUID, body string) error {
	on, err := a.switches.SwitchEnabled(ctx, settingssvc.SwitchAdminWrites)
	if err != nil {
		return err
	}
	if !on {
		return errs.Newf(errs.Unavailable, "管理端只读模式")
	}
	ctx = authn.With(ctx, authn.Principal{UserID: adminID, SessionID: "telegram", Audience: authn.AudienceAdmin})
	return a.support.AgentReply(ctx, supportsvc.AgentReplyInput{TicketID: ticketID, Body: body, Source: supportsvc.SourceTelegram})
}

// supportAdminNotifier 让 support 在建单、用户回复的同一事务里经 notify 往管理员群组排一条工单提醒
// （后台开关没开、群组没配时 notify 什么都不写）。
type supportAdminNotifier struct{ n *notifysvc.Service }

// TicketActivity 在调用方事务里写提醒。
func (a supportAdminNotifier) TicketActivity(ctx context.Context, n supportsvc.AdminTicketNotice) error {
	return a.n.NotifyAdminsTicket(ctx, notifysvc.AdminTicketInput{
		Kind: n.Kind, UserID: n.UserID, TicketID: n.TicketID, MessageID: n.MessageID,
		TicketNo: n.TicketNo, Subject: n.Subject, Body: n.Body, SourceIP: n.SourceIP,
	})
}

// ticketIPLocator 让 notify 的工单提醒把来源 IP 查成归属地一行（没有归属地库时返回空串）。
type ticketIPLocator struct{ r *geoip.Resolver }

// Locate 返回 IP 的归属地展示文本；库没装或查不到返回空串。
func (a ticketIPLocator) Locate(ip string) string {
	if a.r == nil {
		return ""
	}
	return a.r.Lookup(ip).Display
}

var _ notifysvc.IPLocator = ticketIPLocator{}

// defenseAlerts 让 security 的节点防御告警评估经 notify 往管理员群组排提醒（群组没配时 notify 什么都不写、返回 false）。
type defenseAlerts struct{ n *notifysvc.Service }

// NotifyAdminsDefense 转给 notify；两边的字段一一对应。
func (a defenseAlerts) NotifyAdminsDefense(ctx context.Context, d securitysvc.DefenseAlert) (bool, error) {
	return a.n.NotifyAdminsDefense(ctx, notifysvc.DefenseAlert{Key: d.Key, Title: d.Title, Server: d.Server, Detail: d.Detail, Advice: d.Advice})
}

var _ securitysvc.DefenseAlertSender = defenseAlerts{}

// contentSubscribeLinks 让 content 的知识库占位变量 {{subscribeUrl}} 经 subscription 取用户端主体的订阅链接：
// 多份生效订阅时取凭据最新的那份（MyLinks 已按凭据创建时间倒序）。
type contentSubscribeLinks struct{ s *subsvc.Service }

// CurrentLink 返回 ctx 里用户端主体最新一份生效订阅的订阅链接；没有生效订阅返回空串。
func (a contentSubscribeLinks) CurrentLink(ctx context.Context) (string, error) {
	links, err := a.s.MyLinks(ctx)
	if err != nil {
		return "", err
	}
	for _, l := range links {
		if !l.Expired {
			return l.URL, nil
		}
	}
	return "", nil
}

var (
	_ notifysvc.SubscribeLinks        = notifySubscribeLinks{}
	_ notifysvc.Balances              = notifyBalances{}
	_ notifysvc.TicketReplier         = notifyTicketReplier{}
	_ notifysvc.SubscriptionSummaries = (*subsvc.Service)(nil)
	_ notifysvc.Admins                = (*authsvc.Service)(nil)
	_ supportsvc.Settings             = (*settingssvc.Service)(nil)
	_ supportsvc.AdminTicketNotifier  = supportAdminNotifier{}
	_ contentsvc.Site                 = (*settingssvc.Service)(nil)
	_ contentsvc.SubscribeLinks       = contentSubscribeLinks{}
)

// opsDefenseAdapter 把 security 的节点防御视图转给 identity 的用户画像（按 IP 查，只读）。
type opsDefenseAdapter struct {
	d *securitysvc.Service
}

var _ identitysvc.OpsDefense = opsDefenseAdapter{}

func (a opsDefenseAdapter) UserDefense(ctx context.Context, ips []string) (identitysvc.DefenseView, error) {
	v := a.d.UserDefense(ctx, ips)
	out := identitysvc.DefenseView{Worst: v.Worst, Blocked: v.Blocked, Sources: make([]identitysvc.DefenseSource, 0, len(v.Sources))}
	for _, s := range v.Sources {
		row := identitysvc.DefenseSource{
			Source: s.Source, Kind: s.Class.Kind, Domestic: s.Class.Domestic, ASN: s.Class.ASN, ASName: s.Class.ASName,
			Country: s.Class.Country, Confidence: s.Class.Confidence, Blocked: s.Blocked, Level: s.Level, Events: s.Events,
		}
		if s.Risk != nil {
			row.Score = s.Risk.Score
			row.Band = string(s.Risk.Band)
			for _, e := range s.Risk.Evidence {
				row.Evidence = append(row.Evidence, identitysvc.DefenseEvidence{Code: e.Code, Points: e.Points, Detail: e.Detail})
			}
		}
		if s.RuleExpiresAt != nil {
			if t, err := time.Parse(time.RFC3339, *s.RuleExpiresAt); err == nil {
				row.RuleExpiresAt = &t
			}
		}
		if s.LastSeen != "" {
			if t, err := time.Parse(time.RFC3339, s.LastSeen); err == nil {
				row.LastSeen = &t
			}
		}
		out.Sources = append(out.Sources, row)
	}
	return out, nil
}

// guardAlerts 让防御中心的告警经 notify 往管理员群组排提醒（群组没配时 notify 什么都不写、返回 false）。
type guardAlerts struct{ n *notifysvc.Service }

// NotifyAdminsDefense 转给 notify；两边的字段一一对应。
func (a guardAlerts) NotifyAdminsDefense(ctx context.Context, d securitysvc.Alert) (bool, error) {
	return a.n.NotifyAdminsDefense(ctx, notifysvc.DefenseAlert{Key: d.Key, Title: d.Title, Server: d.Server, Detail: d.Detail, Advice: d.Advice,
		Trace: d.Trace, Source: notifysvc.AlertSourceSubDefense, Severity: d.Severity})
}

// guardBlockedSubs 让拦截报告按令牌哈希找回那份订阅（subscription 的 BlockedTokenOwner）。
type guardBlockedSubs struct{ s *subsvc.Service }

// BlockedTokenOwner 转给 subscription；两边的字段一一对应。
func (a guardBlockedSubs) BlockedTokenOwner(ctx context.Context, hashHex string) (securitysvc.BlockedSub, bool, error) {
	b, ok, err := a.s.BlockedTokenOwner(ctx, hashHex)
	return securitysvc.BlockedSub(b), ok, err
}

// TokenOwners 转给 subscription：按令牌哈希批量认主人，给拦截记录标账号。
func (a guardBlockedSubs) TokenOwners(ctx context.Context, hashHexes []string) (map[string]uuid.UUID, error) {
	return a.s.TokenOwners(ctx, hashHexes)
}

// TokenHashesByUsers 转给 subscription：访问日志按账号筛被拦记录时取他名下的令牌哈希。
func (a guardBlockedSubs) TokenHashesByUsers(ctx context.Context, userIDs []uuid.UUID) ([]string, error) {
	return a.s.TokenHashesByUsers(ctx, userIDs)
}

// accessBlocksAdapter 把防御中心拦下的请求交给 identity 的访问日志（「被拦截」分段）。
type accessBlocksAdapter struct{ s *securitysvc.Service }

var _ identitysvc.AccessBlocks = accessBlocksAdapter{}

// BlockedHits 转给 security 的 HitEvents；两边字段一一对应。
func (a accessBlocksAdapter) BlockedHits(ctx context.Context, q identitysvc.BlockedHitQuery) ([]identitysvc.BlockedHit, error) {
	rows, err := a.s.HitEvents(ctx, securitysvc.HitQuery(q))
	if err != nil {
		return nil, err
	}
	out := make([]identitysvc.BlockedHit, 0, len(rows))
	for _, r := range rows {
		out = append(out, identitysvc.BlockedHit(r))
	}
	return out, nil
}

// traceRulesAdapter 把溯源页「加入名单」转给防御中心的 AddRules（kind 恒为 ip，名单自己的校验与审计照旧）。
type traceRulesAdapter struct{ s *securitysvc.Service }

var _ identitysvc.TraceRules = traceRulesAdapter{}

// AddIPRule 加一条 IP 名单；名单里本来就有时 existing 为真。
func (a traceRulesAdapter) AddIPRule(ctx context.Context, in identitysvc.TraceRuleInput) (bool, error) {
	res, err := a.s.AddRules(ctx, securitysvc.AddRulesInput{
		Kind: securitysvc.KindIP, Action: in.Action, Scope: in.Scope, Note: in.Note, Reason: in.Reason,
		Values: []string{in.IP}, ExpiresMinutes: in.ExpiresMinutes,
	})
	if err != nil {
		return false, err
	}
	return res.Added == 0 && res.Existing > 0, nil
}

// IsOwnIP 报告地址是不是自家服务器或标成「自己的机器」的网段。
func (a traceRulesAdapter) IsOwnIP(ctx context.Context, ip netip.Addr) (bool, error) {
	return a.s.IsOwnAddr(ctx, ip)
}

// guardFetches 把订阅拉取日志按来源 IP 聚合的头部交给防御中心做归属分析（经 subscription 现成的溯源读）。
type guardFetches struct{ s *subsvc.Service }

// FetchIPs 取时间窗内拉取次数最多的 limit 个来源 IP（明文）。
func (a guardFetches) FetchIPs(ctx context.Context, since time.Time, limit int) ([]securitysvc.FetchIP, error) {
	set, err := a.s.TraceFetchIPs(ctx, identitysvc.TraceFetchIPQuery{Since: since, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.FetchIP, 0, len(set.Rows))
	for _, r := range set.Rows {
		if r.IP != "" {
			out = append(out, securitysvc.FetchIP{IP: r.IP, Fetches: r.Fetches})
		}
	}
	return out, nil
}

// FetchRows 逐行取拉取日志（明文），时间从旧到新。
func (a guardFetches) FetchRows(ctx context.Context, since time.Time, limit int) ([]securitysvc.FetchRow, error) {
	rows, err := a.s.FetchRows(ctx, since, limit)
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.FetchRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, securitysvc.FetchRow{At: r.At, RequestID: r.RequestID, IP: r.IP, UserAgent: r.UserAgent, Family: r.Family, Result: r.Result, UserID: r.UserID,
			SubscriptionID: r.SubscriptionID, Reseller: r.Reseller})
	}
	return out, nil
}

// ResellerSubFacts 取每份分销订阅的事实：属主、开通时间、是否生效、近期流量。
func (a guardFetches) ResellerSubFacts(ctx context.Context, usedSince time.Time) ([]securitysvc.ResellerSubFact, error) {
	rows, err := a.s.ResellerSubFacts(ctx, usedSince)
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.ResellerSubFact, 0, len(rows))
	for _, r := range rows {
		out = append(out, securitysvc.ResellerSubFact{SubscriptionID: r.SubscriptionID, OwnerID: r.UserID, Created: r.Created, Active: r.Active, UsedBytes: r.UsedBytes})
	}
	return out, nil
}

// FetchDaily 按用户按天（北京时间）汇总 [from, to) 内的拉取。
func (a guardFetches) FetchDaily(ctx context.Context, from, to time.Time) ([]securitysvc.DailyRow, error) {
	rows, err := a.s.FetchDaily(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.DailyRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, securitysvc.DailyRow{UserID: r.UserID, Day: r.Day, Pulls: r.Pulls, Failures: r.Failures, IPs: r.IPs})
	}
	return out, nil
}

// AccountFacts 取账号的订阅事实：开通时间、是否生效、近期流量。
func (a guardFetches) AccountFacts(ctx context.Context, usedSince time.Time) ([]securitysvc.AccountFact, error) {
	rows, err := a.s.AccountFacts(ctx, usedSince)
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.AccountFact, 0, len(rows))
	for _, r := range rows {
		out = append(out, securitysvc.AccountFact{UserID: r.UserID, Created: r.Created, Active: r.Active, UsedBytes: r.UsedBytes})
	}
	return out, nil
}

// guardAccounts 让案件里能停用与恢复账号：走身份模块的 SetStatus（它自己写审计、吊销会话、拦「改自己」和「最后一个管理员」）。
type guardAccounts struct{ id *identitysvc.Service }

// Suspend 停用账号。
func (a guardAccounts) Suspend(ctx context.Context, userID uuid.UUID, reason string) error {
	return a.id.SetStatus(ctx, userID, identitysvc.StatusSuspended, reason)
}

// Restore 恢复账号。
func (a guardAccounts) Restore(ctx context.Context, userID uuid.UUID) error {
	return a.id.SetStatus(ctx, userID, identitysvc.StatusActive, "")
}

func fetchRowsOf(rows []subsvc.FetchRowView) []securitysvc.FetchRow {
	out := make([]securitysvc.FetchRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, securitysvc.FetchRow{At: r.At, RequestID: r.RequestID, IP: r.IP, UserAgent: r.UserAgent, Family: r.Family, Result: r.Result, UserID: r.UserID})
	}
	return out
}

// FetchByIP 取某个来源 IP 的拉取（新到旧）。
func (a guardFetches) FetchByIP(ctx context.Context, ip string, since time.Time, limit int) ([]securitysvc.FetchRow, error) {
	rows, err := a.s.FetchByIP(ctx, ip, since, limit)
	return fetchRowsOf(rows), err
}

// FetchByUser 取某个账号的拉取（新到旧）。
func (a guardFetches) FetchByUser(ctx context.Context, userID uuid.UUID, since time.Time, limit int) ([]securitysvc.FetchRow, error) {
	rows, err := a.s.FetchByUser(ctx, userID, since, limit)
	return fetchRowsOf(rows), err
}

// FetchByRequestID 只传所查编号的拉取投影，不走会解封 IP 和 UA 的行为画像读口。
func (a guardFetches) FetchByRequestID(ctx context.Context, id string, limit int) ([]securitysvc.RequestFetch, error) {
	rows, err := a.s.FetchByRequestID(ctx, id, limit)
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.RequestFetch, 0, len(rows))
	for _, r := range rows {
		out = append(out, securitysvc.RequestFetch(r))
	}
	return out, nil
}

// guardMarks 让防御中心按订阅水印标记查回账号：标记由订阅模块按凭据算，这里只换类型。
type guardMarks struct{ s *subsvc.Service }

func (a guardMarks) MarkOwners(ctx context.Context, text string) ([]securitysvc.MarkRef, error) {
	owners, err := a.s.MarkOwners(ctx, text)
	if err != nil {
		return nil, err
	}
	out := make([]securitysvc.MarkRef, 0, len(owners))
	for _, o := range owners {
		out = append(out, securitysvc.MarkRef{Mark: o.Mark, UserID: o.UserID, CredentialID: o.CredentialID, Revoked: o.Revoked})
	}
	return out, nil
}

// accessHealthAlerts 让 access 的记录器健康告警经 notify 往管理员群组排提醒（群组没配时 notify 什么都不写、返回 false）。
// 复用 notify 的「节点类告警」通道与去重（键前缀 defense:），文案由 access 自己写。
type accessHealthAlerts struct{ n *notifysvc.Service }

// NotifyAdmins 转给 notify；两边的字段一一对应。
func (a accessHealthAlerts) NotifyAdmins(ctx context.Context, d accesssvc.Alert) (bool, error) {
	return a.n.NotifyAdminsDefense(ctx, notifysvc.DefenseAlert{Key: d.Key, Title: d.Title, Server: d.Server, Detail: d.Detail, Advice: d.Advice,
		Source: notifysvc.AlertSourceAccess, Severity: notifysvc.AlertCritical})
}

var _ accesssvc.AlertSender = accessHealthAlerts{}

// ownerChain 给 IP 画像的「归属单位」做分层：纯真库优先（IPv4，中文单位名更准），没有结果再用外部库的 AS 组织名。
// 只用于展示，不参与判定。
type ownerChain struct {
	q   *qqwry.DB
	ext *geoip.External
}

func (o ownerChain) Lookup(addr netip.Addr) string {
	s, _ := o.LookupWithSource(addr)
	return s
}

// LookupWithSource 同 Lookup，另外说明来自哪一路：纯真库还是补漏的外部库（IP 情报页要标出来，对账时分得清）。
func (o ownerChain) LookupWithSource(addr netip.Addr) (string, string) {
	if o.q != nil {
		if s := o.q.Lookup(addr); s != "" {
			return s, securitysvc.OwnerFromQQWry
		}
	}
	if s := o.ext.Lookup(addr).Org; s != "" {
		return s, securitysvc.OwnerFromFallback
	}
	return "", ""
}

var _ securitysvc.OwnerSourceLookup = ownerChain{}

// guardGeo 把 geoip.Resolver 包成 guard 画像要的归属地查询。
type guardGeo struct{ r *geoip.Resolver }

func (g guardGeo) Lookup(addr netip.Addr) securitysvc.GeoView {
	l := g.r.Lookup(addr.String())
	return securitysvc.GeoView{Country: l.Country, Region: l.Region, City: l.City, ISP: l.ISP, Display: l.Display}
}

// supportAttachmentAlerts 让工单附件对账在字节表超标时经 notify 进告警中心（每天一条）。
type supportAttachmentAlerts struct{ n *notifysvc.Service }

// AttachmentStorageHigh 实现 supportsvc.AttachmentAlerts。
func (a supportAttachmentAlerts) AttachmentStorageHigh(ctx context.Context, bytes int64) error {
	return a.n.RaiseStorageAlert(ctx, bytes, time.Now().UTC().Format("20060102"))
}

var _ supportsvc.AttachmentAlerts = supportAttachmentAlerts{}

// accessSwitchListener 接 settings 的开关变更：访问留证开关切换提交后，让节点会话按新值重新协商 access_v1
// （打开后已连着的节点马上开始上传，关掉后停止上传）。只有 serve 装配了会话管理，worker 里 node 什么也不做。
type accessSwitchListener struct{ node *nodesvc.Service }

// SwitchChanged 实现 settingssvc.SwitchChangeListener。
func (a accessSwitchListener) SwitchChanged(_ context.Context, code string, enabled bool) {
	if code == settingssvc.SwitchSecurityAccessEvidence {
		a.node.RenegotiateAccess(enabled)
	}
}

var _ settingssvc.SwitchChangeListener = accessSwitchListener{}

// switchAccountDirectory 让 settings 的发布开关名单经 identity 按邮箱找账号、批量读账号；只有 active 账号算在名单里。
type switchAccountDirectory struct{ id *identitysvc.Service }

func toSwitchAccount(u identitysvc.User) settingssvc.SwitchAccount {
	return settingssvc.SwitchAccount{UserID: u.ID, Email: u.Email, Active: u.Status == identitysvc.StatusActive}
}

// AccountByEmail 实现 settingssvc.AccountDirectory。
func (d switchAccountDirectory) AccountByEmail(ctx context.Context, email string) (settingssvc.SwitchAccount, bool, error) {
	u, err := d.id.FindByEmail(ctx, email)
	if errs.As(err).Code == errs.NotFound {
		return settingssvc.SwitchAccount{}, false, nil
	}
	if err != nil {
		return settingssvc.SwitchAccount{}, false, err
	}
	return toSwitchAccount(u), true, nil
}

// Accounts 实现 settingssvc.AccountDirectory。
func (d switchAccountDirectory) Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]settingssvc.SwitchAccount, error) {
	users, err := d.id.GetMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]settingssvc.SwitchAccount, len(users))
	for id, u := range users {
		out[id] = toSwitchAccount(u)
	}
	return out, nil
}

var _ settingssvc.AccountDirectory = switchAccountDirectory{}

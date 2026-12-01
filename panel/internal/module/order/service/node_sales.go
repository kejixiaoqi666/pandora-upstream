package service

// 删节点时收尾「单独卖的这个节点」（C2，规划第 5 节「删除节点时的节点授权退款」）：节点商品下架；
// 没到期的独立节点授权作废，付过钱的部分按剩余天数退到余额。退不退按这条授权上有没有购买单算，不看来源：
// 后台送的授权上用户又付钱续过，续的那几段照退；送的那段、长期有效的授权只作废不退（待拍板清单第 32 项）。
//
// 退多少：这条授权上每张已履约购买单买下的那一段（付费段）没用完的部分，实付 ×（剩余天数 ÷ 这一段的总天数），
// 续过几次就加几次，每张单向零截断到分。实付 = max(小计 − 折扣 − 免掉的零头, 0)（与换套餐的付费基数同口径，余额抵的也算实付）。
// 付费段是履约时记下的真实起止（order_node_periods：subsvc.ApplyNodePurchase 实际加上的那一段，新开从付款时刻起，
// 续费从当时的到期日起）；后台之后改到期、再送都不挪动它（PR #79 补审阻塞 1）。剩余天数不超过授权现在的到期
// （后台改短过就按改后的算，改长的部分是送的，不退）。后台改短之后再买，新的一段从改短后的到期起，会与之前的段重叠：
// 按购买先后，每张后买的单把之前各段截到它的起点（分母仍是原段长），重叠的那几天只算在后买的段上（C2f 审查阻塞 2，第二轮阻塞 1）。
// 兼容口径（00199 之前履约、回填恢复不了的单没有记下的段）：记了段的单永远按记下的段算；只有没段的那几张单按原来的重排估——
// 只看上一条授权结束之后履约、没记段的单，订单开的授权从第一张的履约时刻往后首尾相接，后台送的授权上续的从授权现在的到期时间往前排；
// 估出的段放回它在购买先后里的位置，与记下的段一起截（第二轮阻塞 2）。每张单的剩余天数不超过它那一段的总天数，所以逐单不超过它
// 自己的实付（C2f 审查阻塞 1）。估出的位置本身可能与真实的段错开而多退，上限是这些单的实付（已知限制，协调线程 12-01 定可以接受）。
// 剩余天数向上取整（用过的不满一天也按没用算），所以当天买当天删全退，最后一天退一天；只按天算，
// 预检看到的合计在同一天里一般不会变，删除时带回来对得上。
//
// 有效的付费授权（PaidGrants）：还生效、有到期、上面有实付为正且（截过之后）还没用完的付费段，记下的段与估出的段同一个判断。
// 删服务器按它挡（第 86 项），不看退款是否为正：实付很小时
// 按分向零截断会退 0 元，但它仍是付费的（PR #79 补审应改 2）。付费部分已用完、只剩赠送时间的不算，照第 32 项作废（协调线程 12-01 定）。
//
// 记账：每条授权一笔 node_grant_refund（借 平台收入 / 贷 用户余额，来源是授权，同一条授权只退一次）。
// 佣金不冲回：与换套餐退差价（plan_change_refund）、分销销毁（reseller_refund）一致，退款不动已计提的佣金。
//
// 锁序：先不加锁读授权、算钱、记账（科目按 id 升序），最后收回授权并核对收回的正是算钱时读到的那些
// （期间有人续费或新买就整笔回滚 409）。节点购买的结算是「订单 → 商品（共享锁）→ 平台收入科目 → 订阅 → 授权行」，
// 先锁授权再记账会与它反序互等。

import (
	"context"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// NodeRefundNotifier 由 notify 实现（app 装配适配器）：删节点退了款，在同一事务里给授权的主人排一条站内信；返回错误时整笔回滚。
type NodeRefundNotifier interface {
	NodeGrantRefunded(ctx context.Context, n NodeRefundNotice) error
}

// NodeRefundNotice 是一条被退款的授权的通知内容。
type NodeRefundNotice struct {
	UserID   uuid.UUID
	GrantID  uuid.UUID
	NodeName string
	Amount   decimal.Decimal
}

// UseNodeRefundNotifier 只在启动装配时调用（不并发安全）。
func (s *Service) UseNodeRefundNotifier(n NodeRefundNotifier) { s.nodeRefund = n }

// NodeGrantRefund 是一条授权要退的钱。
type NodeGrantRefund struct {
	GrantID uuid.UUID
	UserID  uuid.UUID
	Amount  decimal.Decimal
}

// NodeSales 是删一个节点对「单独卖的这个节点」的影响：在售商品、会退款的授权与合计、只作废不退款的人数。
type NodeSales struct {
	// ActiveProducts 是会下架的在售商品名
	ActiveProducts []string
	Refunds        []NodeGrantRefund
	RefundTotal    decimal.Decimal
	// VoidOnly 是此刻有效、但不退钱的授权数（后台送的，或找不到购买单的）；到期未翻状态的不算
	VoidOnly int
	// PaidGrants 是此刻有效、付费段还没用完的授权数（含按分截断后退 0 元的）：删服务器据此挡（第 86 项）
	PaidGrants int
}

// ReasonRefundChanged 是 409 的 fields.reason：删除时重算的退款合计与预检看到的不一致。
const ReasonRefundChanged = "refund_changed"

// PreviewNodeSales 是删节点预检里的商品与授权退款部分：只读，不加锁。
func (s *Service) PreviewNodeSales(ctx context.Context, nodeID uuid.UUID) (NodeSales, error) {
	products, err := s.catalog.NodeProductsOfNode(ctx, nodeID)
	if err != nil {
		return NodeSales{}, err
	}
	out, _, err := s.nodeSales(ctx, nodeID, products)
	return out, err
}

// WindDownNodeSales 在调用方（node 的删节点）事务里收尾：重算退款，与 expectedRefund（预检看到的合计）不一致回 409
// （fields 带 reason = refund_changed 与新的 refund_total 分、refund_users）；一致就下架商品、逐条记退款并通知、收回授权。
func (s *Service) WindDownNodeSales(ctx context.Context, nodeID uuid.UUID, nodeName string, expectedRefund decimal.Decimal) (NodeSales, error) {
	var out NodeSales
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		products, err := s.catalog.NodeProductsOfNode(ctx, nodeID)
		if err != nil {
			return err
		}
		var seen []subsvc.NodeGrant
		out, seen, err = s.nodeSales(ctx, nodeID, products)
		if err != nil {
			return err
		}
		if !out.RefundTotal.Equal(expectedRefund) {
			return refundChangedError(out)
		}
		if _, err := s.catalog.ArchiveNodeProductsOfNode(ctx, nodeID); err != nil {
			return err
		}
		for _, r := range out.Refunds {
			if _, err := s.ledger.Post(ctx, ledgersvc.Posting{
				Kind:       ledgersvc.KindNodeGrantRefund,
				SourceType: ledgersvc.SourceNodeGrant,
				SourceID:   r.GrantID,
				Memo:       "节点「" + nodeName + "」已删除，没用完的天数退回余额",
				Legs: []ledgersvc.Leg{
					{Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: r.Amount},
					{Account: ledgersvc.UserAccount(ledgersvc.UserBalance, r.UserID), Direction: ledgersvc.Credit, Amount: r.Amount},
				},
			}); err != nil {
				return err
			}
			if s.nodeRefund != nil {
				if err := s.nodeRefund.NodeGrantRefunded(ctx, NodeRefundNotice{
					UserID: r.UserID, GrantID: r.GrantID, NodeName: nodeName, Amount: r.Amount,
				}); err != nil {
					return err
				}
			}
		}
		return s.revokeNodeGrantsAsSeen(ctx, nodeID, nodeName, seen)
	})
	if err != nil {
		return NodeSales{}, err
	}
	return out, nil
}

// revokeNodeGrantsAsSeen 收回这个节点上没收回的授权，并核对收回的与算钱时读到的 seen 一致（同一批、到期与订单都没变）。
// seen 必须是算钱用的那一份，不能在这里重读：删节点卡在下架商品上时，续费结算可能已经提交，重读会读到续过的授权、核对恒等，
// 续费那一段就既不退钱也被收回（PR #79 审查阻塞 1）。
func (s *Service) revokeNodeGrantsAsSeen(ctx context.Context, nodeID uuid.UUID, nodeName string, seen []subsvc.NodeGrant) error {
	revoked, err := s.subs.RevokeNodeGrantsOnNode(ctx, nodeID, nodeName)
	if err != nil {
		return err
	}
	if !sameGrants(seen, revoked) {
		return errs.Newf(errs.Conflict, "这个节点上刚有人买了或续了，请重新查看删除的影响")
	}
	return nil
}

func sameGrants(a, b []subsvc.NodeGrant) bool {
	if len(a) != len(b) {
		return false
	}
	key := func(g subsvc.NodeGrant) string {
		k := g.ID.String()
		if g.ExpiresAt != nil {
			k += "|" + g.ExpiresAt.UTC().Format(time.RFC3339Nano)
		}
		if g.OrderID != nil {
			k += "|" + g.OrderID.String()
		}
		return k
	}
	set := make(map[string]bool, len(a))
	for _, g := range a {
		set[key(g)] = true
	}
	for _, g := range b {
		if !set[key(g)] {
			return false
		}
	}
	return true
}

func refundChangedError(n NodeSales) error {
	e := errs.Newf(errs.Conflict, "退款金额变了（现在是 "+n.RefundTotal.StringFixed(2)+" 元、"+
		strconv.Itoa(len(n.Refunds))+" 人），请重新查看删除的影响再确认")
	e.Fields = map[string]string{
		"reason":       ReasonRefundChanged,
		"refund_total": strconv.FormatInt(money.MustCents(n.RefundTotal), 10),
		"refund_users": strconv.Itoa(len(n.Refunds)),
	}
	return e
}

// nodeSales 读授权与购买单、算退款（同一份算法给预检与删除用），连同读到的授权一起返回（删除时拿它核对收回的那批）。
func (s *Service) nodeSales(ctx context.Context, nodeID uuid.UUID, products []catalogsvc.NodeProductRef) (NodeSales, []subsvc.NodeGrant, error) {
	out := NodeSales{ActiveProducts: []string{}, Refunds: []NodeGrantRefund{}, RefundTotal: decimal.Zero}
	productIDs := make([]uuid.UUID, 0, len(products))
	for _, p := range products {
		productIDs = append(productIDs, p.ID)
		if p.Active {
			out.ActiveProducts = append(out.ActiveProducts, p.Name)
		}
	}
	grants, err := s.subs.NodeGrantsOnNode(ctx, nodeID)
	if err != nil {
		return NodeSales{}, nil, err
	}
	var buyers []uuid.UUID
	for _, g := range grants {
		if g.Effective && g.ExpiresAt != nil {
			buyers = append(buyers, g.UserID)
		}
	}
	purchases := map[uuid.UUID][]repo.NodePurchase{}
	priorEnds := map[uuid.UUID]time.Time{}
	if len(buyers) > 0 {
		rows, err := s.repo.NodePurchasesOf(ctx, productIDs, buyers)
		if err != nil {
			return NodeSales{}, nil, err
		}
		// 履约为空、已整单退回余额的节点单（C1a 的 node_purchase_refund）没给授权加过时长，不算一段已付时长，否则会退两次
		ids := make([]uuid.UUID, 0, len(rows))
		for _, p := range rows {
			ids = append(ids, p.OrderID)
		}
		refunded, err := s.ledger.SourcesPosted(ctx, ledgersvc.KindNodePurchaseRefund, ledgersvc.SourceOrder, ids)
		if err != nil {
			return NodeSales{}, nil, err
		}
		for _, p := range rows {
			if !refunded[p.OrderID] {
				purchases[p.UserID] = append(purchases[p.UserID], p)
			}
		}
		if priorEnds, err = s.subs.NodeGrantPriorEnds(ctx, nodeID); err != nil {
			return NodeSales{}, nil, err
		}
	}
	now := s.clock()
	for _, g := range grants {
		if !g.Effective {
			continue
		}
		amount, paidLive := decimal.Zero, false
		if g.ExpiresAt != nil {
			amount, paidLive = spansRefund(cutOverlaps(grantSpans(g, purchases[g.UserID], priorEnds[g.UserID])), *g.ExpiresAt, now)
		}
		if paidLive {
			out.PaidGrants++
		}
		if !amount.IsPositive() {
			out.VoidOnly++
			continue
		}
		out.Refunds = append(out.Refunds, NodeGrantRefund{GrantID: g.ID, UserID: g.UserID, Amount: amount})
		out.RefundTotal = out.RefundTotal.Add(amount)
	}
	return out, grants, nil
}

// paidSpan 是一张购买单买下的一段时间与它的实付；until 是这一段最多数到哪儿（被后一段截过时早于 end，分母仍按 end − start）。
type paidSpan struct {
	start, end, until time.Time
	paid              decimal.Decimal
}

func purchasePaid(p repo.NodePurchase) decimal.Decimal {
	return decimal.Max(p.SubtotalAmount.Sub(p.DiscountAmount).Sub(p.WaivedAmount), decimal.Zero)
}

// grantSpans 是一条有到期的有效授权上的付费段，按购买先后排（purchases 已按履约时刻、id 排好）：记在这条授权上的单用记下的
// 真实起止；上一条授权结束（priorEnd）之后履约、没记段的单按兼容口径估（legacySpans），估出的段放回它在购买先后里的位置。
func grantSpans(g subsvc.NodeGrant, purchases []repo.NodePurchase, priorEnd time.Time) []paidSpan {
	var spans []paidSpan
	var unrecorded []repo.NodePurchase
	var slots []int // 没记段的单在 spans 里的位置
	for _, p := range purchases {
		switch {
		case p.PeriodGrantID != nil:
			if *p.PeriodGrantID == g.ID {
				spans = append(spans, paidSpan{start: *p.PeriodStart, end: *p.PeriodEnd, until: *p.PeriodEnd, paid: purchasePaid(p)})
			}
		case !p.FulfilledAt.Before(priorEnd):
			unrecorded = append(unrecorded, p)
			slots = append(slots, len(spans))
			spans = append(spans, paidSpan{})
		}
	}
	for i, sp := range legacySpans(unrecorded, *g.ExpiresAt, g.Source != subsvc.NodeGrantSourceOrder) {
		spans[slots[i]] = sp
	}
	return spans
}

// cutOverlaps 按购买先后截重叠：每张后买的单把它之前各段最多能数到的地方截到它的起点。后台改短到期后再买，新段从改短后的到期起，
// 与之前的段重叠的那几天只算在新段上；被改短拿走、整段落在新段之后的，截空。不能按起点排：被拿走的那段起点晚，
// 排到新段后面会反过来截新段（C2f 第二轮审查阻塞 1）。
func cutOverlaps(spans []paidSpan) []paidSpan {
	for j := 1; j < len(spans); j++ {
		for i := range j {
			if spans[j].start.Before(spans[i].until) {
				spans[i].until = spans[j].start
			}
		}
	}
	return spans
}

// legacySpans 是没记下付费段的单按原来的重排估的段（兼容口径）：afterGift 为假（订单开的授权）从第一张的履约时刻往后接，
// 为真（后台送的授权上续的）从 expires 往前排（每张的时长按它履约时刻起算的一个周期量）。
func legacySpans(cur []repo.NodePurchase, expires time.Time, afterGift bool) []paidSpan {
	spans := make([]paidSpan, len(cur))
	if afterGift {
		end := expires
		for i := len(cur) - 1; i >= 0; i-- {
			span := purchaseEnd(cur[i], cur[i].FulfilledAt).Sub(cur[i].FulfilledAt)
			spans[i] = paidSpan{start: end.Add(-span), end: end, until: end, paid: purchasePaid(cur[i])}
			end = spans[i].start
		}
		return spans
	}
	var prevEnd time.Time
	for i, p := range cur {
		start := p.FulfilledAt
		if prevEnd.After(start) {
			start = prevEnd
		}
		end := purchaseEnd(p, start)
		spans[i] = paidSpan{start: start, end: end, until: end, paid: purchasePaid(p)}
		prevEnd = end
	}
	return spans
}

// spansRefund 是这些付费段在 now 时要退的钱（逐段 实付 × 剩余天数 ÷ 总天数，向零截到分），以及有没有实付为正、还没用完的段。
// 总天数按 end − start，剩余天数数到 until 与授权到期里早的那个。
func spansRefund(spans []paidSpan, expires, now time.Time) (decimal.Decimal, bool) {
	total, live := decimal.Zero, false
	for _, sp := range spans {
		days := int64((sp.end.Sub(sp.start) + day/2) / day)
		if days <= 0 || !sp.paid.IsPositive() {
			continue
		}
		left := min(daysLeft(sp.start, sp.until, expires, now), days)
		if left > 0 {
			live = true
		}
		total = total.Add(money.MulRatio(sp.paid, left, days))
	}
	return total, live
}

// purchaseEnd 是一张购买单从 start 起买下的那一段的期末（与履约顺延同一个 PeriodEndFor）。
func purchaseEnd(p repo.NodePurchase, start time.Time) time.Time {
	return subsvc.PeriodEndFor(start, subsvc.PriceSnapshot{Interval: p.SnapshotInterval, IntervalCount: p.SnapshotIntervalCount})
}

// daysLeft 是 [start, end) 这段里 now 之后、授权到期前还没用的天数，向上取整。
func daysLeft(start, end, expires, now time.Time) int64 {
	if expires.Before(end) {
		end = expires
	}
	if now.After(start) {
		start = now
	}
	left := end.Sub(start)
	if left <= 0 {
		return 0
	}
	return int64((left + day - 1) / day)
}

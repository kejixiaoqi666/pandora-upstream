package service

// 删节点时收尾「单独卖的这个节点」（C2，规划第 5 节「删除节点时的节点授权退款」）：节点商品下架；
// 没到期的独立节点授权作废，付过钱的部分按剩余天数退到余额。退不退按这条授权上有没有购买单算，不看来源：
// 后台送的授权上用户又付钱续过，续的那几段照退；送的那段、长期有效的授权只作废不退（待拍板清单第 32 项）。
//
// 退多少：这条授权现在这一段里的每张已履约购买单各算各的，实付 ×（剩余天数 ÷ 这张单买的总天数），续过几次就加几次，
// 每张单向零截断到分。实付 = max(小计 − 折扣 − 免掉的零头, 0)（与换套餐的付费基数同口径，余额抵的也算实付）。
// 每张单覆盖的时段按履约的顺延规则重排（subsvc.ApplyNodePurchase：没有有效授权时新开，有就从原到期日往后接）：
//   - 订单开的授权：第一张从履约时刻起，之后每张接在前一张的期末；期末不超过授权现在的到期时间
//     （后台改短过就按改后的算，改长的部分是送的，不退）。
//   - 后台送的授权上续的：付费段都接在送的那段之后，从授权现在的到期时间往前排（每张的时长按它履约时刻起算的一个周期量），
//     送的那段在最前、不退。后台在续费之后又改过到期时间的，按改后的到期往前排。
// 剩余天数向上取整（用过的不满一天也按没用算），所以当天买当天删全退，最后一天退一天；只按天算，
// 预检看到的合计在同一天里一般不会变，删除时带回来对得上。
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
		amount := decimal.Zero
		if g.ExpiresAt != nil {
			amount = grantRefund(purchases[g.UserID], priorEnds[g.UserID], *g.ExpiresAt, now, g.Source != subsvc.NodeGrantSourceOrder)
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

// grantRefund 算一条授权要退的钱：只看晚于 priorEnd（这个用户在这个节点上上一条授权结束的时刻）履约的购买单，
// 按文件头的规则排时段：afterGift 为假（订单开的授权）从第一张的履约时刻往后接，为真（后台送的授权上续的）从 expires 往前排。
// purchases 已按履约时刻排好。
func grantRefund(purchases []repo.NodePurchase, priorEnd, expires, now time.Time, afterGift bool) decimal.Decimal {
	cur := make([]repo.NodePurchase, 0, len(purchases))
	for _, p := range purchases {
		if !p.FulfilledAt.Before(priorEnd) {
			cur = append(cur, p)
		}
	}
	starts := make([]time.Time, len(cur))
	ends := make([]time.Time, len(cur))
	if afterGift {
		end := expires
		for i := len(cur) - 1; i >= 0; i-- {
			span := purchaseEnd(cur[i], cur[i].FulfilledAt).Sub(cur[i].FulfilledAt)
			starts[i], ends[i] = end.Add(-span), end
			end = starts[i]
		}
	} else {
		var prevEnd time.Time
		for i, p := range cur {
			start := p.FulfilledAt
			if prevEnd.After(start) {
				start = prevEnd
			}
			starts[i], ends[i] = start, purchaseEnd(p, start)
			prevEnd = ends[i]
		}
	}
	total := decimal.Zero
	for i, p := range cur {
		days := int64((ends[i].Sub(starts[i]) + day/2) / day)
		paid := decimal.Max(p.SubtotalAmount.Sub(p.DiscountAmount).Sub(p.WaivedAmount), decimal.Zero)
		if days <= 0 || !paid.IsPositive() {
			continue
		}
		total = total.Add(money.MulRatio(paid, min(daysLeft(starts[i], ends[i], expires, now), days), days))
	}
	return total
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

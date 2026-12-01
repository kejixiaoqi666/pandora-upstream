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
// 兼容口径（00202 之前履约、回填恢复不了的单没有记下的段）：记了段的单永远按记下的段算；只有没段的那几张单估——
// 只看上一条授权结束之后履约、没记段的单，留在它在购买先后里的位置（estimateSpans）：订单开的授权上的第一张从履约时刻起，
// 其余每一串连着的没记段的单从后面那段记了段的起点（没有就是授权到期）往回排，整串的剩余天数按每天单价从高到低分、分母取周期在日历上最短的长度（runDays）。
// 估出的段不截别的段（位置可能是错的，C2f 第三、四轮审查），只被后买的记了段的单截（第二轮阻塞 2）。只接受多退、不接受少退，
// 每张单的剩余天数不超过它那一段的总天数，所以逐单不超过它自己的实付（协调线程 12-01 定）。
// 剩余天数向上取整（用过的不满一天也按没用算），所以当天买当天删全退，最后一天退一天；只按天算，
// 预检看到的合计在同一天里一般不会变，删除时带回来对得上。
//
// 有效的付费授权（PaidGrants）：还生效、有到期、上面有实付为正且（截过之后）还没用完的付费段；估出的段只要终点在授权到期之前也算
// （之后那段分不清是送的还是付费的，保守挡，第三轮审查应改 2）。删服务器按它挡（第 86 项），不看退款是否为正：实付很小时
// 按分向零截断会退 0 元，但它仍是付费的（PR #79 补审应改 2）。记了段、付费部分已用完、只剩赠送时间的不算，照第 32 项作废（协调线程 12-01 定）。
//
// 记账：每条授权一笔 node_grant_refund（借 平台收入 / 贷 用户余额，来源是授权，同一条授权只退一次）。
// 佣金不冲回：与换套餐退差价（plan_change_refund）、分销销毁（reseller_refund）一致，退款不动已计提的佣金。
//
// 锁序：先不加锁读授权、算钱、记账（科目按 id 升序），最后收回授权并核对收回的正是算钱时读到的那些
// （期间有人续费或新买就整笔回滚 409）。节点购买的结算是「订单 → 商品（共享锁）→ 平台收入科目 → 订阅 → 授权行」，
// 先锁授权再记账会与它反序互等。

import (
	"context"
	"slices"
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

// paidSpan 是一张购买单买下的一段时间与它的实付；until 是这一段最多数到哪儿（被后买的段截过时早于 end，分母仍按 end − start）。
// estimated 是没记段、按兼容口径估出来的：位置可能是错的，不拿它去截别的段。
type paidSpan struct {
	start, end, until time.Time
	paid              decimal.Decimal
	estimated         bool
	// run 是往回排的那一串没记段的单的编号（同一串同号，从 1 起）；记了段的、订单开的授权上按履约时刻估的第一张为 0
	run int
	// minDays 非 0 时是往回排的段的分母：这个周期在日历上最短的长度（shortestPeriodDays）。往回推出的那一期可能比真实的长
	// （落进 31 天的月、真实是 28 天的二月），每天单价被算低会少退（C2f 第六轮双审阻塞 1）
	minDays int64
}

// days 是这一段的总天数（段长按天四舍五入），退款的分母；往回排的段取周期最短的长度。
func (sp paidSpan) days() int64 {
	if sp.minDays > 0 {
		return sp.minDays
	}
	return int64((sp.end.Sub(sp.start) + day/2) / day)
}

// shortestPeriodDays 是这个价格一整期在日历上最短的天数（月 28、季 89、半年 181、年 365、两年 730、三年 1095）。
// PeriodEndFor 用 AddDate（日子溢出顺延）：从某月任一天起推 n 个月的长度只取决于起始月，所以枚举 2027–2030（含一个闰年）
// 每月 1 日起算就覆盖了所有可能的长度；站点时区的夏令时只差一小时，被 days() 的按天四舍五入吸收。节点价加档要重新核
// （node_sales_period_test.go 的 nodeTierShortest）。
func shortestPeriodDays(p subsvc.PriceSnapshot) int64 {
	best := int64(-1)
	for y := 2027; y <= 2030; y++ {
		for m := time.January; m <= time.December; m++ {
			st := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
			if d := int64((subsvc.PeriodEndFor(st, p).Sub(st) + day/2) / day); best < 0 || d < best {
				best = d
			}
		}
	}
	return best
}

func purchasePaid(p repo.NodePurchase) decimal.Decimal {
	return decimal.Max(p.SubtotalAmount.Sub(p.DiscountAmount).Sub(p.WaivedAmount), decimal.Zero)
}

// grantSpans 是一条有到期的有效授权上的付费段，按购买先后排（purchases 已按履约时刻、id 排好）：记在这条授权上的单用记下的
// 真实起止；上一条授权结束（priorEnd）之后履约、没记段的单按兼容口径估（estimateSpans），留在它在购买先后里的位置。
func grantSpans(g subsvc.NodeGrant, purchases []repo.NodePurchase, priorEnd time.Time) []paidSpan {
	var spans []paidSpan
	var from []repo.NodePurchase // 与 spans 一一对应，估算时取没记段那几张的履约时刻与周期
	for _, p := range purchases {
		switch {
		case p.PeriodGrantID != nil:
			if *p.PeriodGrantID == g.ID {
				spans = append(spans, paidSpan{start: *p.PeriodStart, end: *p.PeriodEnd, until: *p.PeriodEnd, paid: purchasePaid(p)})
				from = append(from, p)
			}
		case !p.FulfilledAt.Before(priorEnd):
			spans = append(spans, paidSpan{paid: purchasePaid(p), estimated: true})
			from = append(from, p)
		}
	}
	estimateSpans(spans, from, *g.ExpiresAt, g.Source != subsvc.NodeGrantSourceOrder)
	return spans
}

// estimateSpans 给没记段的单估位置（兼容口径，C2f 第三到第五轮审查）。只接受多退、逐单不超过实付（协调线程 12-01 定）：
// 订单开的授权上的第一张单从履约时刻起推一个周期（授权就是它开的）；其余每一串连着的没记段的单，从紧跟在后面那段记了段的
// 起点（后面没有记了段的就是授权现在的到期）往回首尾相接，每张按日历往回推一个周期，同一串记同一个 run。
// 往回排只定这串在哪儿结束；分母取周期最短的长度（minDays，第六轮双审阻塞 1），每张剩多少天不按它自己估出的位置算，
// 由 runDays 按整串分（第五轮审查阻塞：改短改进了后面那张时，它按整一期往回推的起点比真实的早，前面那张跟着落进已经过去的
// 时间里，少退）。
//
// 往后接会把后台延长之后才买的单放早、算成用完（第三轮 P4、第四轮 Q1）；所有没记段的单共用一个锚会把排在记了段之后才买的单
// 挪到前面（第四轮阻塞）。
func estimateSpans(spans []paidSpan, from []repo.NodePurchase, expires time.Time, afterGift bool) {
	anchor, run := expires, 1
	for i := len(spans) - 1; i >= 0; i-- {
		p := from[i]
		switch {
		case !spans[i].estimated:
			anchor = spans[i].start
			run++
		case i == 0 && !afterGift:
			end := purchaseEnd(p, p.FulfilledAt)
			spans[i].start, spans[i].end, spans[i].until = p.FulfilledAt, end, end
		default:
			price := subsvc.PriceSnapshot{Interval: p.SnapshotInterval, IntervalCount: p.SnapshotIntervalCount}
			start := subsvc.PeriodStartFor(anchor, price)
			spans[i].start, spans[i].end, spans[i].until, spans[i].run = start, anchor, anchor, run
			spans[i].minDays = shortestPeriodDays(price)
			anchor = start
		}
	}
}

// cutOverlaps 按购买先后截重叠：每张后买、记了段的单把之前各段最多能数到的地方截到它的起点。后台改短到期后再买，新段从改短后的
// 到期起，与之前的段重叠的那几天只算在新段上；被改短拿走、整段落在新段之后的，截空。不能按起点排：被拿走的那段起点晚，
// 排到新段后面会反过来截新段（C2f 第二轮审查阻塞 1）。估出的段不截别的段：它的位置可能是错的，从到期往回排时可能落进前面
// 记了段的段里，拿它截会把真实付过钱的段截掉、少退（第四轮应改 3，「记段 → 续没记段 → 后台改短」截了只退 17.12、应退 100.16）；
// 代价是真被改短过的会多退前一段剩下的部分（第四轮 Q1 多退 0.97），按「分不清时宁可多退」保留。它自己照样被后买的记了段的单截。
func cutOverlaps(spans []paidSpan) []paidSpan {
	for j := 1; j < len(spans); j++ {
		if spans[j].estimated {
			continue
		}
		for i := range j {
			if spans[j].start.Before(spans[i].until) {
				spans[i].until = spans[j].start
			}
		}
	}
	return spans
}

// spansRefund 是这些付费段在 now 时要退的钱（逐段 实付 × 剩余天数 ÷ 总天数，向零截到分），以及有没有实付为正、还没用完的段。
// 总天数按 end − start；剩余天数：记了段的与按履约时刻估的数到 until 与授权到期里早的那个，往回排的那几串按 runDays 分。
func spansRefund(spans []paidSpan, expires, now time.Time) (decimal.Decimal, bool) {
	runLeft := runDays(spans, expires, now)
	total, live := decimal.Zero, false
	for k, sp := range spans {
		days := sp.days()
		if days <= 0 || !sp.paid.IsPositive() {
			continue
		}
		left, ok := runLeft[k]
		if !ok {
			left = min(daysLeft(sp.start, sp.until, expires, now), days)
		}
		// 估出的段终点在授权到期之前：之后那段时间分不清是送的还是付费的，保守算作付费授权（第三轮审查应改 2，协调线程定）
		if left > 0 || sp.estimated && sp.end.Before(expires) {
			live = true
		}
		total = total.Add(money.MulRatio(sp.paid, left, days))
	}
	return total, live
}

// runDays 给往回排的每一串没记段、实付为正的单分剩余天数（C2f 第五轮审查阻塞，协调线程定用 Opus 的贪心；第六轮双审阻塞 1、2 改了
// 分母与终点）。前提两条：
//   - 终点：这串最晚能数到的地方 last 取这串所有段的 until 里最晚的，0 元的单也算（这串在哪儿结束与付没付钱无关；只从实付为正的
//     单里取，最后一张是 0 元时终点被提前，前面付过钱的单算成用完）。真实的段互不重叠，算数的部分都在 min(last, 授权到期) 之前，
//     所以实付为正的 k 张单真实的剩余时间合起来不超过从 now 到那里的时长 T，各自向上取整后合起来不超过 B = ceil(T) + (k − 1)
//     （T 不为正时 B = 0）。不能按精确时长分：两张各剩 0.1 天的单真实各退 1 天，精确时长 0.2 天只够分 1 天（用例「改短落在一天中间」）。
//   - 分母：每张取这个周期在日历上最短的长度 Lmin（minDays），不用往回推出的那一期（可能比真实长度 L 长）。
//
// 证明不少退：一张单真实剩 r 天（r ≤ L）退 实付 × r/L ≤ f(r) = 实付 × min(r, Lmin)/Lmin（r ≤ Lmin 时分母变小，r > Lmin 时右边是实付）。
// f 是凹函数（斜率 实付/Lmin，到 Lmin 封顶），在 Σd ≤ B 的整数分法里按 实付/Lmin 从高到低分（每张不超过 Lmin）取到 Σf 的最大值；
// 真实的剩余天数（截到 Lmin）是其中一种分法，所以 Σ 估算 ≥ Σ f(真实) ≥ Σ 真实。单价相同时后买的先分（与往回排的结果一致，不影响最大值）。
// 每张不超过 Lmin 天，逐单不超过它的实付。每张向零截到分各自截：一串 k 张最多比真实分法少 k − 1 分，每条授权只退一次、不累积。
// 返回 spans 的下标 → 剩余天数（分母是 days()，即 Lmin）。
func runDays(spans []paidSpan, expires, now time.Time) map[int]int64 {
	runs := map[int][]int{}
	lasts := map[int]time.Time{}
	for k, sp := range spans {
		if sp.run > 0 && sp.until.After(lasts[sp.run]) {
			lasts[sp.run] = sp.until
		}
		if sp.run > 0 && sp.paid.IsPositive() && sp.days() > 0 {
			runs[sp.run] = append(runs[sp.run], k)
		}
	}
	out := make(map[int]int64, len(spans))
	for r, ks := range runs {
		budget := daysLeft(now, lasts[r], expires, now)
		if budget > 0 {
			budget += int64(len(ks) - 1)
		}
		// 每天单价高的在前：paid_a ÷ days_a 与 paid_b ÷ days_b 交叉相乘比；相同时后买的（下标大的）在前
		slices.SortStableFunc(ks, func(a, b int) int {
			x, y := spans[a], spans[b]
			if c := y.paid.Mul(decimal.NewFromInt(x.days())).Cmp(x.paid.Mul(decimal.NewFromInt(y.days()))); c != 0 {
				return c
			}
			return b - a
		})
		for _, k := range ks {
			give := min(spans[k].days(), budget)
			out[k] = give
			budget -= give
		}
	}
	return out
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

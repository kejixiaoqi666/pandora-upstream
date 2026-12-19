package service

// 独立节点的用户端商品列表与按价格档取价（2026-11-12 从 node 迁来）：商品与价格属 catalog，买家的套餐与持有情况属 subscription，
// 两边在这里拼：能不能买要有生效的套餐（一次性也算，用户 2026-12-02 定；挂了套餐的商品还得正好是那个套餐），持有授权时是续费。

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// NodeShopItem 是用户端商品列表的一项：在售商品（只带在售价格档）加这个买家当前的持有情况。
type NodeShopItem struct {
	catalogsvc.NodeProduct
	// Held 为真表示买家此刻持有这个节点的有效授权；HeldUntil 为空表示长期有效（后台赠的），不能再买
	Held      bool
	HeldUntil *time.Time
	// Source 是持有授权的来源（admin / order），没持有为空
	Source string
	// BoundSubscription 是持有时节点放在哪一份（为空 = 还没放进任何一份）
	BoundSubscription *uuid.UUID
	// BindTargets 是新买时能放进的那几份（到期晚的在前，第一份是缺省）
	BindTargets []uuid.UUID
}

// NodeShop 列出用户端可见的在售商品：商品在售、节点能卖、买家有资格、至少有一档在售价格；带买家的持有情况。
func (s *Service) NodeShop(ctx context.Context) ([]NodeShopItem, error) {
	userID, err := customerUser(ctx)
	if err != nil {
		return nil, err
	}
	// 发布开关关着：用户端什么都不卖，列表为空
	if on, err := s.released(ctx, settingssvc.SwitchReleaseNodeShop, userID); err != nil || !on {
		return []NodeShopItem{}, err
	}
	products, err := s.catalog.ListNodeProducts(ctx)
	if err != nil {
		return nil, err
	}
	liveSubs, err := s.shopLiveSubs(ctx, userID)
	if err != nil {
		return nil, err
	}
	allowed := planSet(liveSubs)
	held, err := s.subs.HeldNodeGrants(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]NodeShopItem, 0, len(products))
	for _, p := range products {
		_, isHeld := held[p.NodeID]
		if p.Status != catalogsvc.NodeProductActive || !p.NodeLive || (!isHeld && !shopEligible(allowed, p.PlanID)) {
			continue
		}
		active := p.Prices[:0:0]
		for _, pr := range p.Prices {
			if pr.Status == catalogsvc.NodeProductActive {
				active = append(active, pr)
			}
		}
		if len(active) == 0 {
			continue
		}
		p.Prices = active
		it := NodeShopItem{NodeProduct: p, BindTargets: shopTargets(liveSubs, p.PlanID)}
		if g, ok := held[p.NodeID]; ok {
			it.Held, it.HeldUntil, it.Source, it.BoundSubscription = true, g.ExpiresAt, g.Source, g.SubscriptionID
		}
		out = append(out, it)
	}
	return out, nil
}

// NodeOffer 是按价格档解出来的一次独立节点购买：下单时校验过的商品、价格与买家当前的持有情况。
type NodeOffer struct {
	ProductID     uuid.UUID
	ProductName   string
	NodeID        uuid.UUID
	NodeName      string
	PriceID       uuid.UUID
	Interval      string
	IntervalCount int
	Amount        decimal.Decimal
	// Renewal 为真表示买家已有这个节点的有效授权，这次是续费（在原到期日上顺延）
	Renewal bool
	// CurrentEnd 是续费时原授权的到期日
	CurrentEnd *time.Time
	// PlanID 是商品挂的套餐（旧商品为 nil）：新买时绑的那份订阅必须是这个套餐的
	PlanID *uuid.UUID
	// BoundSubscription 是续费时原授权绑的那份订阅（可能为空：还没绑）
	BoundSubscription *uuid.UUID
	// TrafficBytes 是商品此刻的每月流量（00183）；空 = 不限
	TrafficBytes *int64
}

// sameHolding 报告锁后的持有情况与取价时是否一致：是不是续费、原到期日、原来绑的那份都没变。
func (o NodeOffer) sameHolding(g subsvc.HeldNodeGrant, held bool) bool {
	if held != o.Renewal {
		return false
	}
	if !held {
		return true
	}
	return g.ExpiresAt != nil && o.CurrentEnd != nil && g.ExpiresAt.Equal(*o.CurrentEnd) && sameSubID(g.SubscriptionID, o.BoundSubscription)
}

func sameSubID(a, b *uuid.UUID) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// nodePurchaseOffer 校验并解出一次购买：价格档在售、商品在售、节点能卖（catalog 判），买家有资格、对应的开关（新购 / 续费）打开；
// 买家手里是长期有效的授权（后台赠的）时回 Conflict：已经永久拥有，不用再买。lock 为真时锁商品行（建单事务里用）。
func (s *Service) nodePurchaseOffer(ctx context.Context, userID, priceID uuid.UUID, lock bool) (NodeOffer, error) {
	o, err := s.catalog.NodeProductOffer(ctx, priceID, lock)
	if err != nil {
		return NodeOffer{}, err
	}
	allowed, err := s.shopPlanIDs(ctx, userID)
	if err != nil {
		return NodeOffer{}, err
	}
	// 到期了、周期任务还没翻状态的当没有，购买时会顺延成从现在起算
	g, held, err := s.subs.NodeGrantHolding(ctx, o.NodeID, userID)
	if err != nil {
		return NodeOffer{}, err
	}
	// 已持有的是续费：买了之后普通套餐过期不影响它（用户 2026-11-21 定），续费不再要生效套餐；新购才要
	if !held {
		if len(allowed) == 0 {
			return NodeOffer{}, subsvc.ErrNodeNeedsTimedPlan
		}
		if !shopEligible(allowed, o.PlanID) {
			return NodeOffer{}, errs.Newf(errs.Conflict, "需要先有这个商品所属的生效套餐")
		}
	}
	out := NodeOffer{
		ProductID: o.ID, ProductName: o.Name, NodeID: o.NodeID, NodeName: o.NodeName, PriceID: o.Price.ID,
		Interval: o.Price.Interval, IntervalCount: o.Price.IntervalCount, Amount: o.Price.Amount, PlanID: o.PlanID,
		TrafficBytes: o.TrafficBytes,
	}
	if held {
		if g.ExpiresAt == nil {
			return NodeOffer{}, errs.Newf(errs.Conflict, "这个节点你已经长期拥有，不用再买")
		}
		if !o.AllowRenewal {
			return NodeOffer{}, errs.Newf(errs.Conflict, "这个节点暂时不能续费")
		}
		out.Renewal, out.CurrentEnd, out.BoundSubscription = true, g.ExpiresAt, g.SubscriptionID
		return out, nil
	}
	if !o.AllowNew {
		return NodeOffer{}, errs.Newf(errs.Conflict, "这个节点暂时不卖了")
	}
	return out, nil
}

// nodeProductOffers 解出一个商品的全部在售价格档对应的购买（报价用）：每档一条。
// 商品不存在回 NotFound；已下架、节点不能卖或对应开关关着，回与 nodePurchaseOffer 同样的错误。
func (s *Service) nodeProductOffers(ctx context.Context, userID, productID uuid.UUID) ([]NodeOffer, error) {
	p, err := s.catalog.NodeProduct(ctx, productID)
	if err != nil {
		return nil, err
	}
	out := make([]NodeOffer, 0, len(p.Prices))
	for _, pr := range p.Prices {
		if pr.Status != catalogsvc.NodeProductActive {
			continue
		}
		o, err := s.nodePurchaseOffer(ctx, userID, pr.ID, false)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// shopPlanIDs 是买家手里生效中的套餐（一次性也算：用户 2026-12-02 定「有套餐就能买」，取代 11-11 的「一次性不算」；
// 独立节点自带每月流量、单独计费，套餐流量用完节点照常用）。
func (s *Service) shopPlanIDs(ctx context.Context, userID uuid.UUID) (map[uuid.UUID]bool, error) {
	live, err := s.shopLiveSubs(ctx, userID)
	if err != nil {
		return nil, err
	}
	return planSet(live), nil
}

// shopLiveSubs 是买家手里生效中的那几份（一次读完，商品列表用它同时判资格与给每个商品的可选份）。
func (s *Service) shopLiveSubs(ctx context.Context, userID uuid.UUID) ([]subsvc.Summary, error) {
	subs, err := s.subs.ByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	var out []subsvc.Summary
	for _, sub := range subs.Subscriptions {
		if sub.State == subsvc.StateLive {
			out = append(out, sub)
		}
	}
	return out, nil
}

func planSet(live []subsvc.Summary) map[uuid.UUID]bool {
	ids := make(map[uuid.UUID]bool, len(live))
	for _, sub := range live {
		ids[sub.PlanID] = true
	}
	return ids
}

// shopTargets 是新买这个商品时能放进的那几份（到期晚的在前）：商品挂了套餐只能是那个套餐的；
// 没挂套餐的旧商品所在节点不限套餐（与 subscription 的 NodeBindTarget 同口径，不用再按节点查商品）。
func shopTargets(live []subsvc.Summary, planID *uuid.UUID) []uuid.UUID {
	sorted := slices.Clone(live)
	slices.SortStableFunc(sorted, func(a, b subsvc.Summary) int { return b.PeriodEnd.Compare(a.PeriodEnd) })
	out := []uuid.UUID{}
	for _, sub := range sorted {
		if planID == nil || sub.PlanID == *planID {
			out = append(out, sub.ID)
		}
	}
	return out
}

// shopEligible 报告买家能不能买这个商品：要有生效的订阅套餐；商品挂了套餐时还得正好是那个套餐。
// 没挂套餐的旧商品也要求有生效的订阅套餐，不限是哪一个。
func shopEligible(allowed map[uuid.UUID]bool, planID *uuid.UUID) bool {
	if planID == nil {
		return len(allowed) > 0
	}
	return allowed[*planID]
}

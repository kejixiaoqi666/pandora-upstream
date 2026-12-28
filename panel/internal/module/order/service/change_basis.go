package service

// 换套餐剩余价值的输入（折算基数）：subscription 给出每份订阅本周期挂了订单的事件（按先后），本模块读这些订单的付费与
// 计费周期；订阅套餐按付费单接出 PaidSpan，一次性套餐按周期全长与 total 流量配额。
// 报价与后台开单预览一次要折算多份，loadBases 按批读：本周期订单 1 次、订单与订单行各 1 次，套餐类型 1 次。

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// paidKinds 是参与剩余价值基数的订单种类（买下订阅时长或叠加的那几种）。
var paidKinds = map[string]bool{
	KindNew: true, KindRenewal: true, KindUpgrade: true, KindStack: true,
}

// basisSource 是一份要折算的订阅：Kind 是它套餐的类型（catalogsvc.KindSubscription / KindOneTime），Quotas 是它的配额。
type basisSource struct {
	Sub    subsvc.Subscription
	Kind   string
	Quotas []subsvc.Quota
}

// periodOrders 是一批订阅本周期的付费来源订单与每张单的第一条套餐行（按创建先后）。
type periodOrders struct {
	ids    map[uuid.UUID][]uuid.UUID
	orders map[uuid.UUID]model.Order
	items  map[uuid.UUID]model.Item
	prices map[uuid.UUID]catalogsvc.Price // 一次性订单行的价格（取有效天数）
}

// loadPeriodOrders 一次读出 subIDs 本周期的订单与订单行。
func (s *Service) loadPeriodOrders(ctx context.Context, subIDs []uuid.UUID) (periodOrders, error) {
	po := periodOrders{orders: map[uuid.UUID]model.Order{}, items: map[uuid.UUID]model.Item{}, prices: map[uuid.UUID]catalogsvc.Price{}}
	ids, err := s.subs.PeriodOrderIDsBySubscriptions(ctx, subIDs)
	if err != nil {
		return po, err
	}
	po.ids = ids
	var all []uuid.UUID
	for _, id := range subIDs {
		all = append(all, ids[id]...)
	}
	orders, err := s.repo.OrdersByIDs(ctx, all)
	if err != nil {
		return po, err
	}
	for _, o := range orders {
		po.orders[o.ID] = o
	}
	items, err := s.repo.ItemsByOrders(ctx, all)
	if err != nil {
		return po, err
	}
	for _, it := range items {
		if it.PlanID == nil {
			continue
		}
		if _, seen := po.items[it.OrderID]; !seen {
			po.items[it.OrderID] = it
		}
	}
	var priceIDs []uuid.UUID
	for _, it := range po.items {
		if it.PriceID != nil && it.SnapshotInterval != nil && *it.SnapshotInterval == "one_time" {
			priceIDs = append(priceIDs, *it.PriceID)
		}
	}
	if len(priceIDs) > 0 {
		if po.prices, err = s.catalog.PricesByIDs(ctx, priceIDs); err != nil {
			return po, err
		}
	}
	return po, nil
}

// paidOneTime 是一次性订阅本周期付费单买下的时长与 total 流量：任一付费单的价格永久，permanent 为 true；
// 任一付费单的 total 流量不限，unlimited 为 true。
type paidOneTime struct {
	span      time.Duration
	permanent bool
	traffic   int64
	unlimited bool
}

// add 计入一张付费单的订单行。
func (p *paidOneTime) add(it model.Item, po periodOrders) {
	price, ok := po.prices[derefID(it.PriceID)]
	if !ok || price.ValidityDays == nil {
		p.permanent = true
	} else {
		p.span += time.Duration(*price.ValidityDays) * day
	}
	var quotas []struct {
		Metric string `json:"metric"`
		Limit  *int64 `json:"limit"`
		Period string `json:"period"`
	}
	if err := json.Unmarshal([]byte(it.SnapshotQuotas), &quotas); err != nil {
		return
	}
	for _, q := range quotas {
		if q.Metric != catalogsvc.MetricTraffic || q.Period != catalogsvc.PeriodTotal {
			continue
		}
		if q.Limit == nil {
			p.unlimited = true
			continue
		}
		p.traffic = saturatingAdd(p.traffic, *q.Limit)
	}
}

func derefID(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

// saturatingAdd 是不溢出的 int64 相加（流量上限到边界时取最大值）。
func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// basisOf 组一份订阅的折算输入。迁入的订阅没有付费订单，基数就是 0：旧系统的付款不在本账本里，不按现价估成钱。
// 付费单按 subtotal − discount − waived 计；抵扣是估算的换套餐单（CreditEstimated）再扣掉抵扣，只计实付。
func basisOf(src basisSource, orderIDs []uuid.UUID, po periodOrders) prorationBasis {
	sub := src.Sub
	oneTime := src.Kind == catalogsvc.KindOneTime
	b := prorationBasis{
		PeriodStart: sub.PeriodStart,
		PeriodEnd:   sub.PeriodEnd,
		Value:       decimal.Zero,
		OneTime:     oneTime,
		Permanent:   sub.Permanent,
	}
	paidUntil := sub.PeriodStart
	var paid paidOneTime
	for _, id := range orderIDs {
		o, ok := po.orders[id]
		if !ok || !paidKinds[o.Kind] || o.Status != StatusFulfilled {
			continue
		}
		it, ok := po.items[id]
		if !ok {
			continue
		}
		paidPart := o.SubtotalAmount.Sub(o.DiscountAmount).Sub(o.WaivedAmount)
		if o.ShopCost != nil {
			// 分站单客户付的是分站售价，其中利润已记成分销商的佣金；订阅的付费基数只算拿货价，
			// 分销销毁按它折算退回分销商余额，与他在分销中心自己开的一样（利润不随销毁退回，由他与客户自己结）
			paidPart = *o.ShopCost
		}
		if o.CreditEstimated {
			// 估算的抵扣不是用户付的钱：只计实付，否则下一次换套餐或礼品卡换掉会把估算退进余额
			paidPart = paidPart.Sub(o.ProrationCreditAmount)
		}
		b.Value = b.Value.Add(decimal.Max(paidPart, decimal.Zero))
		if oneTime {
			paid.add(it, po)
		} else if it.SnapshotInterval != nil && it.SnapshotIntervalCount != nil {
			paidUntil = subsvc.AddInterval(paidUntil, *it.SnapshotInterval, *it.SnapshotIntervalCount)
		}
	}
	if oneTime {
		// 永久只认付费买下的永久：礼品卡送成永久的，仍按付费天数折
		b.Permanent = paid.permanent && sub.Permanent
		b.PaidSpan = paid.span
		if b.Permanent {
			b.PaidSpan = sub.PeriodEnd.Sub(sub.PeriodStart)
		}
		for _, q := range src.Quotas {
			if q.Metric != catalogsvc.MetricTraffic || q.Period != catalogsvc.PeriodTotal || q.Limit == nil {
				continue
			}
			// 上限只算付费的；已用量不拆付费与赠送，全记在付费上（偏向少折）
			capPaid := *q.Limit
			if !paid.unlimited {
				capPaid = min(capPaid, paid.traffic)
			}
			b.Traffic = append(b.Traffic, trafficAllowance{Cap: capPaid, Consumed: q.Consumed})
		}
		return b
	}
	b.Window = subscriptionWindow(src.Quotas, sub.PeriodEnd)
	b.PaidSpan = paidUntil.Sub(sub.PeriodStart)
	return b
}

// subscriptionWindow 取订阅套餐的流量主行：有 cycle 流量行就用它（不限量为 nil）；没有再取 month 行（按月重置的套餐）。
// 非按月重置套餐上的 month、day 行是独立的滚动窗口，不是主行，有 cycle 行时不看它们。
func subscriptionWindow(quotas []subsvc.Quota, periodEnd time.Time) *trafficWindow {
	pick := func(period string) (subsvc.Quota, bool) {
		for _, q := range quotas {
			if q.Metric == catalogsvc.MetricTraffic && q.Period == period {
				return q, true
			}
		}
		return subsvc.Quota{}, false
	}
	q, ok := pick(catalogsvc.PeriodCycle)
	if !ok {
		if q, ok = pick(catalogsvc.PeriodMonth); !ok {
			return nil
		}
	}
	if q.Limit == nil {
		return nil
	}
	end := periodEnd
	if q.PeriodEnd != nil {
		end = *q.PeriodEnd
	}
	return &trafficWindow{trafficAllowance: trafficAllowance{Cap: *q.Limit, Consumed: q.Consumed}, Start: q.PeriodStart, End: end}
}

// loadBases 批量读折算输入（订阅 id → 输入）。
func (s *Service) loadBases(ctx context.Context, srcs []basisSource) (map[uuid.UUID]prorationBasis, error) {
	bases := make(map[uuid.UUID]prorationBasis, len(srcs))
	if len(srcs) == 0 {
		return bases, nil
	}
	subIDs := make([]uuid.UUID, 0, len(srcs))
	for _, src := range srcs {
		subIDs = append(subIDs, src.Sub.ID)
	}
	po, err := s.loadPeriodOrders(ctx, subIDs)
	if err != nil {
		return nil, err
	}
	for _, src := range srcs {
		bases[src.Sub.ID] = basisOf(src, po.ids[src.Sub.ID], po)
	}
	return bases, nil
}

// loadBasis 读一份订阅的折算输入：配额现读（s.subs.Quotas），套餐类型现读（s.catalog.PlansByIDs）。
func (s *Service) loadBasis(ctx context.Context, sub subsvc.Subscription) (prorationBasis, error) {
	return s.loadBasisOpt(ctx, sub, false)
}

// loadBasisOpt 是 loadBasis；estimate 为真时迁入订阅加估算（只给换套餐，见 change_estimate.go）。
func (s *Service) loadBasisOpt(ctx context.Context, sub subsvc.Subscription, estimate bool) (prorationBasis, error) {
	quotas, err := s.subs.Quotas(ctx, sub.ID)
	if err != nil {
		return prorationBasis{}, err
	}
	plans, err := s.catalog.PlansByIDs(ctx, []uuid.UUID{sub.PlanID})
	if err != nil {
		return prorationBasis{}, err
	}
	plan, ok := plans[sub.PlanID]
	if !ok {
		return prorationBasis{}, catalogsvc.ErrNotFound
	}
	src := []basisSource{{Sub: sub, Kind: plan.Kind, Quotas: quotas}}
	load := s.loadBases
	if estimate {
		load = s.loadChangeBases
	}
	bases, err := load(ctx, src)
	if err != nil {
		return prorationBasis{}, err
	}
	return bases[sub.ID], nil
}

// sourceCredit 是原订阅在 asOf 时刻的剩余价值与明细。
func sourceCredit(b prorationBasis, asOf time.Time) (decimal.Decimal, *CreditDetail) {
	credit, d := prorationCredit(b, asOf)
	return credit, &d
}

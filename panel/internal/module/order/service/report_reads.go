package service

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// ReportOrderCounts 是看板的订单计数。
type ReportOrderCounts struct {
	PaidSince    int64 // status 为 paid 或 fulfilled、paid_at >= since
	Pending      int64 // status = pending_payment（全部）
	ClosedSince  int64 // since 之后取消或超时关闭的（cancelled_at / expired_at >= since；两列各自只在对应状态下非空）
	PendingStale int64 // status = pending_payment、created_at < staleBefore（下单很久还挂着，说明过期任务没跑或卡住）
}

// ReportOrderCounts 一条 SQL 数出看板要的四个订单计数。since 是站点时区今天零点，staleBefore 是「现在 − 30 分钟」，由调用方算。
func (s *Service) ReportOrderCounts(ctx context.Context, since, staleBefore time.Time) (ReportOrderCounts, error) {
	row, err := s.repo.ReportOrderCounts(ctx, since, staleBefore)
	if err != nil {
		return ReportOrderCounts{}, err
	}
	return ReportOrderCounts{
		PaidSince:    row.PaidSince,
		Pending:      row.Pending,
		ClosedSince:  row.ClosedSince,
		PendingStale: row.PendingStale,
	}, nil
}

// PendingStaleCount 查超过 staleBefore 仍未支付的订单数。
func (s *Service) PendingStaleCount(ctx context.Context, staleBefore time.Time) (int64, error) {
	return s.repo.PendingStaleCount(ctx, staleBefore)
}

// KindSales 是窗口内一种订单类型的销售额。
type KindSales struct {
	Kind   string
	Amount decimal.Decimal
	Orders int64
}

// PlanSales 是窗口内一个套餐的销售额。
type PlanSales struct {
	PlanID uuid.UUID
	Name   string
	Amount decimal.Decimal
	Orders int64
}

// ChannelSales 是窗口内一个渠道的套餐销售额与其中续费的部分：retail 零售（含迁入的历史订单），reseller 分销商进货。
type ChannelSales struct {
	Channel string
	Sales   decimal.Decimal
	Renewal decimal.Decimal
}

// SalesBreakdown 是窗口内套餐销售（新购、续费、换套餐、流量加油包，不含充值）按类型、按渠道与按套餐的拆分。
type SalesBreakdown struct {
	Kinds    []KindSales    // 两个渠道合计
	Channels []ChannelSales // 先零售后分销，两行都在（没有销售为 0）
	Plans    []PlanSales    // 实付从高到低
}

// SalesBreakdown 汇总 paid_at 落在 [from, to) 的套餐订单实付。
func (s *Service) SalesBreakdown(ctx context.Context, from, to time.Time) (SalesBreakdown, error) {
	kinds, err := s.repo.SalesByKind(ctx, from, to)
	if err != nil {
		return SalesBreakdown{}, err
	}
	plans, err := s.repo.SalesByPlan(ctx, from, to)
	if err != nil {
		return SalesBreakdown{}, err
	}
	legacyKindRows, err := s.repo.LegacySalesByKind(ctx, from, to)
	if err != nil {
		return SalesBreakdown{}, err
	}
	legacyPlanRows, err := s.repo.LegacySalesByPlan(ctx, from, to)
	if err != nil {
		return SalesBreakdown{}, err
	}
	out := SalesBreakdown{
		Kinds:    make([]KindSales, 0, len(kinds)+len(legacyKindRows)),
		Channels: []ChannelSales{{Channel: ChannelRetail, Sales: decimal.Zero, Renewal: decimal.Zero}, {Channel: ChannelReseller, Sales: decimal.Zero, Renewal: decimal.Zero}},
		Plans:    make([]PlanSales, 0, len(plans)+len(legacyPlanRows)),
	}
	kindIdx := map[string]int{}
	for _, k := range append(kinds, legacyKindRows...) {
		// 迁入的历史订单没有渠道，都是零售
		ch := &out.Channels[0]
		if k.Channel == ChannelReseller || k.Channel == ChannelShop {
			// 分站单是客户付给平台的钱，记在分销一行
			ch = &out.Channels[1]
		}
		ch.Sales = ch.Sales.Add(k.Amount)
		if k.Kind == KindRenewal {
			ch.Renewal = ch.Renewal.Add(k.Amount)
		}
		if i, ok := kindIdx[k.Kind]; ok {
			out.Kinds[i].Amount = out.Kinds[i].Amount.Add(k.Amount)
			out.Kinds[i].Orders += k.Orders
			continue
		}
		kindIdx[k.Kind] = len(out.Kinds)
		out.Kinds = append(out.Kinds, KindSales{Kind: k.Kind, Amount: k.Amount, Orders: k.Orders})
	}
	// 迁入的历史订单没有面板的套餐 id，按名字并进同名的面板套餐（迁入时套餐名保持一致），对不上的单列、PlanID 为零值
	planIdx := map[string]int{}
	for _, p := range plans {
		planIdx[p.Name] = len(out.Plans)
		out.Plans = append(out.Plans, PlanSales{PlanID: p.PlanID, Name: p.Name, Amount: p.Amount, Orders: p.Orders})
	}
	for _, p := range legacyPlanRows {
		if i, ok := planIdx[p.Name]; ok {
			out.Plans[i].Amount = out.Plans[i].Amount.Add(p.Amount)
			out.Plans[i].Orders += p.Orders
			continue
		}
		planIdx[p.Name] = len(out.Plans)
		out.Plans = append(out.Plans, PlanSales{Name: p.Name, Amount: p.Amount, Orders: p.Orders})
	}
	sort.SliceStable(out.Plans, func(i, j int) bool { return out.Plans[i].Amount.GreaterThan(out.Plans[j].Amount) })
	return out, nil
}

// LastPaidAmounts 取每份订阅最近一笔新购或续费订单的实付；没有付费记录的订阅不在结果里。
func (s *Service) LastPaidAmounts(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	rows, err := s.repo.LastPaidBySubscription(ctx, subIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]decimal.Decimal, len(rows))
	for _, r := range rows {
		out[r.SubscriptionID] = r.Amount
	}
	return out, nil
}

// TopupTotals 是 paid_at 落在 [from, to) 的余额充值实付与单数（充值不算套餐销售，不在 SalesBreakdown 里）。
func (s *Service) TopupTotals(ctx context.Context, from, to time.Time) (KindSales, error) {
	row, err := s.repo.TopupTotals(ctx, from, to)
	if err != nil {
		return KindSales{}, err
	}
	return KindSales{Kind: row.Kind, Amount: row.Amount, Orders: row.Orders}, nil
}

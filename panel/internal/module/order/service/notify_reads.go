package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// PaidNotice 是一张已履约、挂在订阅上的订单，notify 写「支付成功」通知用。
type PaidNotice struct {
	OrderID        uuid.UUID
	UserID         uuid.UUID
	OrderNo        string
	Kind           string
	SubscriptionID uuid.UUID
	FulfilledAt    time.Time
	// Total 是订单总额（管理员收款提醒用）
	Total decimal.Decimal
	// 以下是管理员收款提醒的明细（取不到的为零值）：原价、优惠、余额抵扣、渠道实付、支付时间、
	// 第一个订单行的周期快照（Interval 如 month、IntervalCount 如 3）、最近一笔收款的渠道名、方式与渠道单号
	// （后三项来自 payment 的 OrderSummaries；余额付满、没有收款的单为空）
	Subtotal, Discount, BalanceApplied, Payable decimal.Decimal
	PaidAt                                      time.Time
	Interval                                    string
	IntervalCount                               int
	ProviderName, Method, ProviderPayment       string
	// Source、SourceDetail 是下单来源与明细（source.go）；CouponCode 是用了的券码，没用券为空
	Source, SourceDetail, CouponCode string
}

// FulfilledAmount 是一张零售已履约单的履约时间与总额。
type FulfilledAmount struct {
	OrderID     uuid.UUID
	FulfilledAt time.Time
	Total       decimal.Decimal
}

// FulfilledRetailUpTo 取履约时间不早于 from、(履约时间, id) 不超过 (toAt, toID) 的零售已履约单，按 (履约时间, id) 升序，至多 limit 张；
// 给管理员收款提醒算「今日第几单、今日累计」（口径是订单总额；后来退款、不再是已履约的单不算）。
func (s *Service) FulfilledRetailUpTo(ctx context.Context, from, toAt time.Time, toID uuid.UUID, limit int) ([]FulfilledAmount, error) {
	rows, err := s.repo.FulfilledRetailUpTo(ctx, from, toAt, toID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]FulfilledAmount, len(rows))
	for i, r := range rows {
		out[i] = FulfilledAmount{OrderID: r.ID, FulfilledAt: r.FulfilledAt, Total: r.TotalAmount}
	}
	return out, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// PaidForNotify 按 (FulfilledAt, OrderID) 游标翻页取已履约订单（充值单也在内，订阅 id 为零值，只给管理员收款提醒），取 (afterAt, afterID) 之后的至多 limit 张。
// 支付成功通知不进结算事务：通知出错不该牵连一笔已经收到的钱，由 notify 扫描按游标补写、按订单去重。
func (s *Service) PaidForNotify(ctx context.Context, afterAt time.Time, afterID uuid.UUID, limit int) ([]PaidNotice, error) {
	rows, err := s.repo.PaidForNotify(ctx, afterAt, afterID, limit)
	if err != nil {
		return nil, err
	}
	// 收款属 payment：这一页订单的收款摘要一条 SQL 取回（OrderSummaries），不在 order 的 SQL 里连 payment 的表
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	sums, err := s.payments.OrderSummaries(ctx, ids)
	if err != nil {
		return nil, err
	}
	// 券码属 promo：这一页用到的券一次换成码
	var couponIDs []uuid.UUID
	for _, r := range rows {
		if r.CouponID != nil {
			couponIDs = append(couponIDs, *r.CouponID)
		}
	}
	var codes map[uuid.UUID]string
	if len(couponIDs) > 0 {
		if codes, err = s.promo.Codes(ctx, couponIDs); err != nil {
			return nil, err
		}
	}
	out := make([]PaidNotice, len(rows))
	for i, r := range rows {
		out[i] = PaidNotice{OrderID: r.ID, UserID: r.UserID, OrderNo: r.OrderNo, Kind: r.Kind,
			SubscriptionID: r.SubscriptionID, FulfilledAt: r.FulfilledAt, Total: r.TotalAmount,
			Subtotal: r.SubtotalAmount, Discount: r.DiscountAmount, BalanceApplied: r.BalanceApplied, Payable: r.PayableAmount,
			PaidAt: deref(r.PaidAt), Interval: deref(r.Interval), IntervalCount: deref(r.IntervalCount),
			Source: r.Source, SourceDetail: r.SourceDetail}
		if r.CouponID != nil {
			out[i].CouponCode = codes[*r.CouponID]
		}
		// 只认真收到钱的那笔：摘要里的渠道在没有收款时会退到「最近一次发起支付的渠道」，那不是这张单的收款渠道
		if sum := sums[r.ID]; sum.ProviderPaymentID != nil {
			out[i].ProviderName = deref(sum.ProviderName)
			out[i].Method = deref(sum.Method)
			out[i].ProviderPayment = *sum.ProviderPaymentID
		}
	}
	return out, nil
}

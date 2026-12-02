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
	Subtotal, Discount, BalanceApplied, Payable decimal.Decimal
	PaidAt                                      time.Time
	Interval                                    string
	IntervalCount                               int
	ProviderName, Method, ProviderPayment       string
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
	out := make([]PaidNotice, len(rows))
	for i, r := range rows {
		out[i] = PaidNotice{OrderID: r.ID, UserID: r.UserID, OrderNo: r.OrderNo, Kind: r.Kind,
			SubscriptionID: r.SubscriptionID, FulfilledAt: r.FulfilledAt, Total: r.TotalAmount,
			Subtotal: r.SubtotalAmount, Discount: r.DiscountAmount, BalanceApplied: r.BalanceApplied, Payable: r.PayableAmount,
			PaidAt: deref(r.PaidAt), Interval: deref(r.Interval), IntervalCount: deref(r.IntervalCount),
			ProviderName: deref(r.ProviderName), Method: deref(r.Method), ProviderPayment: deref(r.ProviderPayment)}
	}
	return out, nil
}

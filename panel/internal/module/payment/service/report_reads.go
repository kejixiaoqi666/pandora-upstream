package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// StuckCallbackCount 数收到早于 receivedBefore、仍未处理（processing_status = pending）的支付回调；系统状态页的 payment_callbacks 用，调用方传「现在 − 1 分钟」。
func (s *Service) StuckCallbackCount(ctx context.Context, receivedBefore time.Time) (int64, error) {
	return s.repo.StuckCallbackCount(ctx, receivedBefore)
}

// PaymentRhythm 是一段时间里在线渠道收款的节奏，给系统状态的「业务指标」判断「平常常有成交、突然很久一单都没有」。
type PaymentRhythm struct {
	// Count 是窗口里的收款笔数（不含线下收款）。
	Count int64
	// LastAt 是窗口里最近一笔的入账时间，没有为 nil。
	LastAt *time.Time
	// MaxGap 是窗口里相邻两笔之间最长隔了多久（夜里、周末的空档都在里面）。
	MaxGap time.Duration
}

// OnlinePaymentRhythm 读 (since, until] 内在线渠道收款的节奏；线下收款是管理员手工记的，不反映渠道在不在收钱，不算。
func (s *Service) OnlinePaymentRhythm(ctx context.Context, since, until time.Time) (PaymentRhythm, error) {
	row, err := s.repo.OnlinePaymentRhythm(ctx, since, until)
	if err != nil {
		return PaymentRhythm{}, err
	}
	return PaymentRhythm{Count: row.Count, LastAt: row.LastAt, MaxGap: time.Duration(row.MaxGapSecs * float64(time.Second))}, nil
}

// LateAppliedNotice 是一笔已自动转入余额的迟到付款（订单取消或超时后才收到钱），notify 写通知用。
type LateAppliedNotice struct {
	CaseID     uuid.UUID
	UserID     uuid.UUID
	OrderNo    string
	Amount     decimal.Decimal
	ResolvedAt time.Time
}

// LateAppliedForNotify 按 (ResolvedAt, CaseID) 游标翻页取已转入余额的迟到付款，取 (afterAt, afterID) 之后的至多 limit 件。
// 通知不进结算事务：通知出错不该牵连一笔已经入账的钱，由 notify 扫描按游标补写、按案去重。
func (s *Service) LateAppliedForNotify(ctx context.Context, afterAt time.Time, afterID uuid.UUID, limit int) ([]LateAppliedNotice, error) {
	rows, err := s.repo.LateAppliedForNotify(ctx, afterAt, afterID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]LateAppliedNotice, len(rows))
	for i, r := range rows {
		out[i] = LateAppliedNotice{CaseID: r.ID, UserID: r.UserID, OrderNo: r.OrderNo, Amount: r.Amount, ResolvedAt: r.ResolvedAt}
	}
	return out, nil
}

// LateHeldNotice 是一笔收到了、却留在「待处理到账」等人工处理的钱（没开通、也没自动转入余额），notify 提醒管理员用。
type LateHeldNotice struct {
	CaseID     uuid.UUID
	UserID     uuid.UUID
	OrderNo    string
	CaseKind   string
	Amount     decimal.Decimal
	ReceivedAt time.Time
}

// LateHeldForNotify 按 (ReceivedAt, CaseID) 游标翻页取到账不晚于 before、此刻仍挂着的案，取 (afterAt, afterID) 之后的至多 limit 件。
func (s *Service) LateHeldForNotify(ctx context.Context, afterAt time.Time, afterID uuid.UUID, before time.Time, limit int) ([]LateHeldNotice, error) {
	rows, err := s.repo.LateHeldForNotify(ctx, afterAt, afterID, before, limit)
	if err != nil {
		return nil, err
	}
	out := make([]LateHeldNotice, len(rows))
	for i, r := range rows {
		out[i] = LateHeldNotice{CaseID: r.ID, UserID: r.UserID, OrderNo: r.OrderNo, CaseKind: r.CaseKind, Amount: r.Amount, ReceivedAt: r.ReceivedAt}
	}
	return out, nil
}

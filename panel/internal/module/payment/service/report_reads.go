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

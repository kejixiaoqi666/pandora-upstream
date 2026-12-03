package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// CorrectionLeg 保留原始交易与科目形状，供业务层核验补偿依据。
type CorrectionLeg struct {
	Kind        string
	OccurredAt  time.Time
	AccountType string
	OwnerUserID *uuid.UUID
	OwnerRef    string
	Direction   string
	Amount      decimal.Decimal
}

func (r *Repo) CorrectionLegs(ctx context.Context, id uuid.UUID) ([]CorrectionLeg, error) {
	var rows []CorrectionLeg
	err := r.d.Conn(ctx).Raw(`SELECT t.kind,t.occurred_at,a.account_type,a.owner_user_id,a.owner_ref,e.direction,e.amount FROM ledger_transactions t JOIN ledger_entries e ON e.transaction_id=t.id JOIN ledger_accounts a ON a.id=e.account_id WHERE t.id=?`, id).Scan(&rows).Error
	return rows, mapErr(err)
}

// NetRecovered 核对原退款之后的人工余额调整净扣回，避免拿已补回的扣款再冲收入。
func (r *Repo) NetRecovered(ctx context.Context, user uuid.UUID, since time.Time) (decimal.Decimal, error) {
	var amount decimal.Decimal
	err := r.d.Conn(ctx).Raw(`SELECT coalesce(sum(CASE WHEN e.direction='debit' THEN e.amount ELSE -e.amount END),0) FROM ledger_transactions t JOIN ledger_entries e ON e.transaction_id=t.id JOIN ledger_accounts a ON a.id=e.account_id WHERE t.kind='balance_adjusted' AND a.account_type='user_balance' AND a.owner_user_id=? AND t.occurred_at>=?`, user, since).Row().Scan(&amount)
	return amount, mapErr(err)
}

// LockRefundCorrection 串行处理所有补偿，防止两次执行复用扣回流水。
func (r *Repo) LockRefundCorrection(ctx context.Context) error {
	return mapErr(r.d.Conn(ctx).Exec(`SELECT pg_advisory_xact_lock(hashtextextended('ledger:refund_correction',0))`).Error)
}

func (r *Repo) CorrectionExists(ctx context.Context, refund, recovery uuid.UUID) (bool, error) {
	var exists bool
	err := r.d.Conn(ctx).Raw(`SELECT EXISTS(SELECT 1 FROM ledger_transactions WHERE source_type='refund_correction' AND (source_id=? OR memo=?))`, refund, "错误退款扣回重分类："+recovery.String()).Row().Scan(&exists)
	return exists, mapErr(err)
}

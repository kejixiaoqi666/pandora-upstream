package repo

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/payment/model"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// InsertLateCase 插一行；同一笔收款第二个案返回 ErrDuplicate。写前 money.Check(c.Amount)。
func (r *Repo) InsertLateCase(ctx context.Context, c *model.LateCase) error {
	if err := money.Check(c.Amount); err != nil {
		return err
	}
	return mapErr(r.d.Conn(ctx).Create(c).Error)
}

// LockLateCase 按 ID 读一行并 FOR UPDATE。
func (r *Repo) LockLateCase(ctx context.Context, id uuid.UUID) (model.LateCase, bool, error) {
	var rows []model.LateCase
	if err := r.d.Conn(ctx).Where("id = ?", id).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Limit(1).Find(&rows).Error; err != nil {
		return model.LateCase{}, false, err
	}
	if len(rows) == 0 {
		return model.LateCase{}, false, nil
	}
	return rows[0], true, nil
}

// ApplyLateCase suspense → applied：applied_txn_id、resolution_reason、resolved_at = now()、updated_at = now()，WHERE id AND status = 'suspense'。返回是否更新到一行。
func (r *Repo) ApplyLateCase(ctx context.Context, id, txnID uuid.UUID, reason string) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE late_payment_cases SET status = 'applied', applied_txn_id = ?, resolution_reason = ?, resolved_at = now(), updated_at = now() WHERE id = ? AND status = 'suspense'`,
		txnID, reason, id,
	)
	if err := mapErr(res.Error); err != nil {
		return false, err
	}
	return res.RowsAffected == 1, nil
}

// MarkLateRepurchased 记下迟到款自动重买出的新订单：WHERE id AND status = 'applied' AND 还没记过。返回是否更新到一行。
func (r *Repo) MarkLateRepurchased(ctx context.Context, id, orderID uuid.UUID) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE late_payment_cases SET repurchase_order_id = ?, updated_at = now() WHERE id = ? AND status = 'applied' AND repurchase_order_id IS NULL`,
		orderID, id,
	)
	if err := mapErr(res.Error); err != nil {
		return false, err
	}
	return res.RowsAffected == 1, nil
}

// ListLateCases status 为空串列全部，否则只列该状态；ORDER BY (status = 'suspense') DESC, received_at DESC, id DESC；另返回同条件的总数。
func (r *Repo) ListLateCases(ctx context.Context, status string, limit, offset int) ([]model.LateCase, int64, error) {
	// 计数与取页各用一条新链，不复用 Count 之后的语句
	base := func() *gorm.DB {
		q := r.d.Conn(ctx).Model(&model.LateCase{})
		if status != "" {
			q = q.Where("status = ?", status)
		}
		return q
	}
	var total int64
	if err := base().Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []model.LateCase
	order := "(status = 'suspense') DESC, received_at DESC, id DESC"
	if err := base().Order(order).Limit(limit).Offset(offset).Find(&out).Error; err != nil {
		return nil, 0, err
	}
	if out == nil {
		out = []model.LateCase{}
	}
	return out, total, nil
}

// PendingLateTotals status = 'suspense' 的待处理金额合计。
func (r *Repo) PendingLateTotals(ctx context.Context) (decimal.Decimal, error) {
	var total decimal.Decimal
	err := r.d.Conn(ctx).Raw(
		`SELECT coalesce(sum(amount), 0) FROM late_payment_cases WHERE status = 'suspense'`,
	).Row().Scan(&total)
	if err != nil {
		return decimal.Zero, err
	}
	return total, nil
}

// LateAppliedRow 是一笔已转入余额的「订单已取消或超时」迟到付款，notify 写通知用。
type LateAppliedRow struct {
	ID         uuid.UUID       `gorm:"column:id"`
	UserID     uuid.UUID       `gorm:"column:user_id"`
	OrderNo    string          `gorm:"column:order_no"`
	Amount     decimal.Decimal `gorm:"column:amount"`
	ResolvedAt time.Time       `gorm:"column:resolved_at"`
}

// LateAppliedForNotify 取 (resolved_at, id) 在 (afterAt, afterID) 之后、已转入余额的 released_order 案，
// 按 (resolved_at, id) 升序，至多 limit 件。走 late_payment_cases_applied_notify_idx。
func (r *Repo) LateAppliedForNotify(ctx context.Context, afterAt time.Time, afterID uuid.UUID, limit int) ([]LateAppliedRow, error) {
	var out []LateAppliedRow
	err := r.d.Conn(ctx).Raw(`
		SELECT c.id, c.user_id, c.order_no, c.amount, c.resolved_at
		  FROM late_payment_cases c
		 WHERE c.status = 'applied' AND c.case_kind = 'released_order' AND c.repurchase_order_id IS NULL
		   AND (c.resolved_at, c.id) > (?, ?)
		 ORDER BY c.resolved_at, c.id
		 LIMIT ?`, afterAt, afterID, limit).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// LateHeldRow 是一笔还挂在「待处理到账」、没被自动处理的钱（status = suspense），notify 提醒管理员用。
type LateHeldRow struct {
	ID         uuid.UUID       `gorm:"column:id"`
	UserID     uuid.UUID       `gorm:"column:user_id"`
	OrderNo    string          `gorm:"column:order_no"`
	CaseKind   string          `gorm:"column:case_kind"`
	Amount     decimal.Decimal `gorm:"column:amount"`
	ReceivedAt time.Time       `gorm:"column:received_at"`
}

// LateHeldForNotify 取 (received_at, id) 在 (afterAt, afterID) 之后、到账不晚于 before、此刻仍挂着的案，
// 按 (received_at, id) 升序，至多 limit 件。走 00012 的 late_payment_cases_status_idx (status, received_at DESC)。
// 到账后很快被自动处理或后台处理掉的（已不是 suspense）不返回。
func (r *Repo) LateHeldForNotify(ctx context.Context, afterAt time.Time, afterID uuid.UUID, before time.Time, limit int) ([]LateHeldRow, error) {
	var out []LateHeldRow
	err := r.d.Conn(ctx).Raw(`
		SELECT c.id, c.user_id, c.order_no, c.case_kind, c.amount, c.received_at
		  FROM late_payment_cases c
		 WHERE c.status = 'suspense' AND c.received_at <= ?
		   AND (c.received_at, c.id) > (?, ?)
		 ORDER BY c.received_at, c.id
		 LIMIT ?`, before, afterAt, afterID, limit).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// LateCaseKindOf 读一笔收款的挂账案种类（不加锁）；没有挂账案时 ok 为 false。查单回「此前已入账」时用。
func (r *Repo) LateCaseKindOf(ctx context.Context, paymentID uuid.UUID) (string, bool, error) {
	var kinds []string
	if err := r.d.Conn(ctx).Model(&model.LateCase{}).Where("payment_id = ?", paymentID).
		Limit(1).Pluck("case_kind", &kinds).Error; err != nil {
		return "", false, mapErr(err)
	}
	if len(kinds) == 0 {
		return "", false, nil
	}
	return kinds[0], true, nil
}

// LateCaseByPayment 按收款读挂账案并 FOR UPDATE（每笔收款至多一个案）；渠道退款回调自动收口用。
func (r *Repo) LateCaseByPayment(ctx context.Context, paymentID uuid.UUID) (model.LateCase, bool, error) {
	var rows []model.LateCase
	if err := r.d.Conn(ctx).Where("payment_id = ?", paymentID).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Limit(1).Find(&rows).Error; err != nil {
		return model.LateCase{}, false, err
	}
	if len(rows) == 0 {
		return model.LateCase{}, false, nil
	}
	return rows[0], true, nil
}

// RefundLateCase suspense → refunded：refund_txn_id、resolution_reason、resolved_at = now()、updated_at = now()，WHERE id AND status = 'suspense'。返回是否更新到一行。
func (r *Repo) RefundLateCase(ctx context.Context, id, txnID uuid.UUID, reason string) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE late_payment_cases SET status = 'refunded', refund_txn_id = ?, resolution_reason = ?, resolved_at = now(), updated_at = now() WHERE id = ? AND status = 'suspense'`,
		txnID, reason, id,
	)
	if err := mapErr(res.Error); err != nil {
		return false, err
	}
	return res.RowsAffected == 1, nil
}

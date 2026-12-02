package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// ReportOrderCountsRow 是看板订单计数的 SQL 扫描结果。
type ReportOrderCountsRow struct {
	PaidSince    int64 `gorm:"column:paid_since"`
	Pending      int64 `gorm:"column:pending"`
	ClosedSince  int64 `gorm:"column:closed_since"`
	PendingStale int64 `gorm:"column:pending_stale"`
}

// ReportOrderCounts 一条 SQL 数出看板要的四个订单计数。
func (r *Repo) ReportOrderCounts(ctx context.Context, since, staleBefore time.Time) (ReportOrderCountsRow, error) {
	var out ReportOrderCountsRow
	err := r.d.Conn(ctx).Raw(`
		SELECT count(*) FILTER (WHERE status IN ('paid', 'fulfilled') AND paid_at >= ?) AS paid_since,
		       count(*) FILTER (WHERE status = 'pending_payment') AS pending,
		       count(*) FILTER (WHERE coalesce(cancelled_at, expired_at) >= ?) AS closed_since,
		       count(*) FILTER (WHERE status = 'pending_payment' AND created_at < ?) AS pending_stale
		  FROM orders`, since, since, staleBefore).Scan(&out).Error
	if err != nil {
		return ReportOrderCountsRow{}, mapErr(err)
	}
	return out, nil
}

// PendingStaleCount 查超过 staleBefore 仍未支付的订单数（走 status + created_at 索引）。
func (r *Repo) PendingStaleCount(ctx context.Context, staleBefore time.Time) (int64, error) {
	var count int64
	err := r.d.Conn(ctx).Raw(`
		SELECT count(*)
		  FROM orders
		 WHERE status = 'pending_payment' AND created_at < ?`, staleBefore).Scan(&count).Error
	if err != nil {
		return 0, mapErr(err)
	}
	return count, nil
}

// SalesKindRow 是窗口内按订单类型汇总的实付一行。
type SalesKindRow struct {
	Kind   string          `gorm:"column:kind"`
	Amount decimal.Decimal `gorm:"column:amount"`
	Orders int64           `gorm:"column:orders"`
}

// SalesPlanRow 是窗口内按套餐汇总的实付一行。
type SalesPlanRow struct {
	PlanID uuid.UUID       `gorm:"column:plan_id"`
	Name   string          `gorm:"column:name"`
	Amount decimal.Decimal `gorm:"column:amount"`
	Orders int64           `gorm:"column:orders"`
}

// salesOrderCond 是「算进销售额」的订单：新购、续费、换套餐、流量加油包，已付或已履约，paid_at 落在 [from, to)；充值不是套餐销售（叠加、流量重置原来就不在内）。加油包在收入构成里单列一类。
const salesOrderCond = `status IN ('paid', 'fulfilled') AND kind IN ('new', 'renewal', 'upgrade', 'boost') AND paid_at >= ? AND paid_at < ?`

// SalesByKind 一条 SQL 按订单类型汇总实付（含余额支付的部分）与单数。
func (r *Repo) SalesByKind(ctx context.Context, from, to time.Time) ([]SalesKindRow, error) {
	var out []SalesKindRow
	err := r.d.Conn(ctx).Raw(`
		SELECT kind, coalesce(sum(paid_amount), 0) AS amount, count(*) AS orders
		  FROM orders
		 WHERE `+salesOrderCond+`
		 GROUP BY kind`, from, to).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// SalesByPlan 一条 SQL 按套餐汇总实付：一单有多个套餐行时按行金额占比分摊实付，名称取订单行快照。
func (r *Repo) SalesByPlan(ctx context.Context, from, to time.Time) ([]SalesPlanRow, error) {
	var out []SalesPlanRow
	err := r.d.Conn(ctx).Raw(`
		WITH o AS (
		  SELECT id, paid_amount FROM orders WHERE `+salesOrderCond+`
		), i AS (
		  SELECT oi.order_id, oi.plan_id, oi.snapshot_name, oi.line_amount,
		         sum(oi.line_amount) OVER (PARTITION BY oi.order_id) AS total
		    FROM order_items oi JOIN o ON o.id = oi.order_id
		   WHERE oi.plan_id IS NOT NULL
		)
		SELECT i.plan_id, max(i.snapshot_name) AS name,
		       round(sum(CASE WHEN i.total > 0 THEN o.paid_amount * i.line_amount / i.total ELSE 0 END), 2) AS amount,
		       count(DISTINCT i.order_id) AS orders
		  FROM i JOIN o ON o.id = i.order_id
		 GROUP BY i.plan_id
		 ORDER BY amount DESC, i.plan_id`, from, to).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// LastPaidRow 是一份订阅最近一次付费订单的实付。
type LastPaidRow struct {
	SubscriptionID uuid.UUID       `gorm:"column:subscription_id"`
	Amount         decimal.Decimal `gorm:"column:amount"`
}

// LastPaidBySubscription 一条 SQL 取每份订阅最近一笔新购或续费订单的实付（实付为 0 的人工单不算）；ids 为空不查库。
func (r *Repo) LastPaidBySubscription(ctx context.Context, ids []uuid.UUID) ([]LastPaidRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []LastPaidRow
	err := r.d.Conn(ctx).Raw(`
		SELECT DISTINCT ON (subscription_id) subscription_id, paid_amount AS amount
		  FROM orders
		 WHERE subscription_id IN ? AND kind IN ('new', 'renewal') AND status IN ('paid', 'fulfilled') AND paid_amount > 0
		 ORDER BY subscription_id, paid_at DESC`, ids).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// TopupTotals 一条 SQL 汇总 paid_at 落在 [from, to) 的余额充值单实付与单数（每日日报的「充值」一栏）。
func (r *Repo) TopupTotals(ctx context.Context, from, to time.Time) (SalesKindRow, error) {
	var out SalesKindRow
	err := r.d.Conn(ctx).Raw(`
		SELECT 'topup' AS kind, coalesce(sum(paid_amount), 0) AS amount, count(*) AS orders
		  FROM orders
		 WHERE status IN ('paid', 'fulfilled') AND kind = 'topup' AND paid_at >= ? AND paid_at < ?`, from, to).Scan(&out).Error
	if err != nil {
		return SalesKindRow{}, mapErr(err)
	}
	return out, nil
}

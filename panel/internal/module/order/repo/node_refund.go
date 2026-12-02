package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// NodePurchase 是一张已履约的独立节点购买单：谁买的、实付的三项金额、履约时刻（= 授权起算或顺延的时刻）与买的周期；
// 履约时记下了实际买下的那一段（order_node_periods）的，另带那条授权与起止。
type NodePurchase struct {
	OrderID               uuid.UUID       `gorm:"column:order_id"`
	OrderNo               string          `gorm:"column:order_no"`
	UserID                uuid.UUID       `gorm:"column:user_id"`
	SubtotalAmount        decimal.Decimal `gorm:"column:subtotal_amount"`
	DiscountAmount        decimal.Decimal `gorm:"column:discount_amount"`
	WaivedAmount          decimal.Decimal `gorm:"column:waived_amount"`
	FulfilledAt           time.Time       `gorm:"column:fulfilled_at"`
	SnapshotInterval      string          `gorm:"column:snapshot_interval"`
	SnapshotIntervalCount int             `gorm:"column:snapshot_interval_count"`
	// PeriodGrantID、PeriodStart、PeriodEnd 是记下的那一段；没记（00205 之前履约、回填恢复不了的）为 nil
	PeriodGrantID *uuid.UUID `gorm:"column:period_grant_id"`
	PeriodStart   *time.Time `gorm:"column:period_start"`
	PeriodEnd     *time.Time `gorm:"column:period_end"`
}

// InsertNodePeriod 记下一张节点购买单履约时实际给授权加上的那一段（只插不改）。
func (r *Repo) InsertNodePeriod(ctx context.Context, orderID, grantID uuid.UUID, start, end time.Time) error {
	return mapErr(r.d.Conn(ctx).Exec(
		`INSERT INTO order_node_periods (order_id, grant_id, starts_at, ends_at) VALUES (?, ?, ?, ?)`,
		orderID, grantID, start, end).Error)
}

// NodePurchasesOf 是这些用户在这些节点商品上已履约的购买单，连同记下的付费段，按用户、履约时刻、id 排（删节点算授权退款用）。
// 一条 SQL，从订单行的 order_items_node_product_idx 进，付费段按主键连。永不为 nil。
func (r *Repo) NodePurchasesOf(ctx context.Context, productIDs, userIDs []uuid.UUID) ([]NodePurchase, error) {
	out := []NodePurchase{}
	if len(productIDs) == 0 || len(userIDs) == 0 {
		return out, nil
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT o.id AS order_id, o.order_no, o.user_id, o.subtotal_amount, o.discount_amount, o.waived_amount,
		       o.fulfilled_at, i.snapshot_interval, i.snapshot_interval_count,
		       p.grant_id AS period_grant_id, p.starts_at AS period_start, p.ends_at AS period_end
		  FROM order_items i JOIN orders o ON o.id = i.order_id
		  LEFT JOIN order_node_periods p ON p.order_id = o.id
		 WHERE i.node_product_id IN ? AND o.user_id IN ? AND o.kind = 'node' AND o.status = 'fulfilled'
		   AND o.fulfilled_at IS NOT NULL AND i.snapshot_interval IS NOT NULL AND i.snapshot_interval_count IS NOT NULL
		 ORDER BY o.user_id, o.fulfilled_at, o.id`, productIDs, userIDs).Scan(&out).Error
	return out, mapErr(err)
}

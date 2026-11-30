package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// NodePurchase 是一张已履约的独立节点购买单：谁买的、实付的三项金额、履约时刻（= 授权起算或顺延的时刻）与买的周期。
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
}

// NodePurchasesOf 是这些用户在这些节点商品上已履约的购买单，按用户、履约时刻、id 排（删节点算授权退款用）。
// 一条 SQL，从订单行的 order_items_node_product_idx 进。永不为 nil。
func (r *Repo) NodePurchasesOf(ctx context.Context, productIDs, userIDs []uuid.UUID) ([]NodePurchase, error) {
	out := []NodePurchase{}
	if len(productIDs) == 0 || len(userIDs) == 0 {
		return out, nil
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT o.id AS order_id, o.order_no, o.user_id, o.subtotal_amount, o.discount_amount, o.waived_amount,
		       o.fulfilled_at, i.snapshot_interval, i.snapshot_interval_count
		  FROM order_items i JOIN orders o ON o.id = i.order_id
		 WHERE i.node_product_id IN ? AND o.user_id IN ? AND o.kind = 'node' AND o.status = 'fulfilled'
		   AND o.fulfilled_at IS NOT NULL AND i.snapshot_interval IS NOT NULL AND i.snapshot_interval_count IS NOT NULL
		 ORDER BY o.user_id, o.fulfilled_at, o.id`, productIDs, userIDs).Scan(&out).Error
	return out, mapErr(err)
}

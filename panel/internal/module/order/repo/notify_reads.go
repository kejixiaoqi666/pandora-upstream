package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// PaidNoticeRow 是一张已履约订单的通知素材。
type PaidNoticeRow struct {
	ID             uuid.UUID `gorm:"column:id"`
	UserID         uuid.UUID `gorm:"column:user_id"`
	OrderNo        string    `gorm:"column:order_no"`
	Kind           string    `gorm:"column:kind"`
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	FulfilledAt    time.Time `gorm:"column:fulfilled_at"`
	// TotalAmount 是订单总额（管理员收款提醒用）
	TotalAmount decimal.Decimal `gorm:"column:total_amount"`
	// 以下是管理员收款提醒的明细：金额构成、第一个订单行的周期快照。
	// 最近一笔收款的渠道、方式与渠道单号在 payment 的表里，由 service 经 payment 的 OrderSummaries 批量补上，这里不连别的模块的表
	SubtotalAmount decimal.Decimal `gorm:"column:subtotal_amount"`
	DiscountAmount decimal.Decimal `gorm:"column:discount_amount"`
	BalanceApplied decimal.Decimal `gorm:"column:balance_applied"`
	PayableAmount  decimal.Decimal `gorm:"column:payable_amount"`
	PaidAt         *time.Time      `gorm:"column:paid_at"`
	Interval       *string         `gorm:"column:snapshot_interval"`
	IntervalCount  *int            `gorm:"column:snapshot_interval_count"`
	// 下单来源与券（券码属 promo，由 service 经 promo 的 Codes 一页一次换成码）
	Source       string     `gorm:"column:source"`
	SourceDetail string     `gorm:"column:source_detail"`
	CouponID     *uuid.UUID `gorm:"column:coupon_id"`
}

// FulfilledAmountRow 是一张零售已履约单的履约时间与总额（收款提醒算「今日第几单、今日累计」用）。
type FulfilledAmountRow struct {
	ID          uuid.UUID       `gorm:"column:id"`
	FulfilledAt time.Time       `gorm:"column:fulfilled_at"`
	TotalAmount decimal.Decimal `gorm:"column:total_amount"`
}

// FulfilledRetailUpTo 取 fulfilled_at >= from、(fulfilled_at, id) <= (toAt, toID) 的零售已履约单
// （分销单不算：钱在分销商充值时收过），按 (fulfilled_at, id) 升序，至多 limit 行。
// 上界带上 id：同一时刻履约的几张单，排在 toID 后面的不读进来。走 orders_fulfilled_idx。
func (r *Repo) FulfilledRetailUpTo(ctx context.Context, from, toAt time.Time, toID uuid.UUID, limit int) ([]FulfilledAmountRow, error) {
	var out []FulfilledAmountRow
	err := r.d.Conn(ctx).Raw(`
		SELECT o.id, o.fulfilled_at, o.total_amount
		  FROM orders o
		 WHERE o.status = 'fulfilled' AND o.channel = 'retail'
		   AND o.fulfilled_at >= ? AND (o.fulfilled_at, o.id) <= (?, ?)
		 ORDER BY o.fulfilled_at, o.id
		 LIMIT ?`, from, toAt, toID, limit).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// PaidForNotify 取 (fulfilled_at, id) 在 (afterAt, afterID) 之后、挂在订阅上的已履约订单（充值单没有订阅，2026-11-26 起也在内，SubscriptionID 为零值，只给管理员收款提醒），
// 按 (fulfilled_at, id) 升序，至多 limit 张。分销单不在内：一批开几百份，不给分销商发几百封「已开通」、也不给管理员发收款提醒（钱早在充值时收过）。
// 走 orders_fulfilled_idx。
func (r *Repo) PaidForNotify(ctx context.Context, afterAt time.Time, afterID uuid.UUID, limit int) ([]PaidNoticeRow, error) {
	var out []PaidNoticeRow
	err := r.d.Conn(ctx).Raw(`
		SELECT o.id, o.user_id, o.order_no, o.kind, COALESCE(o.subscription_id, '00000000-0000-0000-0000-000000000000'::uuid) AS subscription_id, o.fulfilled_at, o.total_amount,
		       o.subtotal_amount, o.discount_amount, o.balance_applied, o.payable_amount, o.paid_at,
		       o.source, o.source_detail, o.coupon_id,
		       it.snapshot_interval, it.snapshot_interval_count
		  FROM orders o
		  LEFT JOIN LATERAL (
		        SELECT i.snapshot_interval, i.snapshot_interval_count
		          FROM order_items i WHERE i.order_id = o.id ORDER BY i.created_at, i.id LIMIT 1) it ON true
		 WHERE o.status = 'fulfilled' AND (o.subscription_id IS NOT NULL OR o.kind = 'topup') AND o.channel = 'retail' AND (o.fulfilled_at, o.id) > (?, ?)
		 ORDER BY o.fulfilled_at, o.id
		 LIMIT ?`, afterAt, afterID, limit).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

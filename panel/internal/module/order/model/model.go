// Package model 是 order 模块的 GORM 结构体：只有字段和标签，表结构见迁移 00013_order.sql。
// jsonb 列（订单行的权益、配额快照）用 string 承载 JSON 数组文本，由 service 编解码。
package model

import (
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Order 是 orders 表的一行。
type Order struct {
	ID                    uuid.UUID       `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	OrderNo               string          `gorm:"column:order_no"`
	UserID                uuid.UUID       `gorm:"column:user_id;type:uuid"`
	Kind                  string          `gorm:"column:kind"`
	Status                string          `gorm:"column:status"`
	SubtotalAmount        decimal.Decimal `gorm:"column:subtotal_amount"`
	DiscountAmount        decimal.Decimal `gorm:"column:discount_amount"`
	ProrationCreditAmount decimal.Decimal `gorm:"column:proration_credit_amount"`
	WaivedAmount          decimal.Decimal `gorm:"column:waived_amount"`
	// ExtendDays 是换套餐单（迁入订阅按估算折算）抵扣超出新价的部分折成的延长天数，履约时加在新周期期末上；其余订单恒为 0
	ExtendDays int `gorm:"column:extend_days"`
	// CreditEstimated 为真时这张换套餐单的抵扣是按迁入订阅估算的（00184）：算付费基数时扣掉抵扣，只计实付
	CreditEstimated   bool            `gorm:"column:credit_estimated"`
	TotalAmount       decimal.Decimal `gorm:"column:total_amount"`
	BalanceApplied    decimal.Decimal `gorm:"column:balance_applied"`
	PayableAmount     decimal.Decimal `gorm:"column:payable_amount"`
	PaidAmount        decimal.Decimal `gorm:"column:paid_amount"`
	CouponID          *uuid.UUID      `gorm:"column:coupon_id;type:uuid"`
	CreatedBy         *uuid.UUID      `gorm:"column:created_by;type:uuid"`
	ManualReason      *string         `gorm:"column:manual_reason"`
	SubscriptionID    *uuid.UUID      `gorm:"column:subscription_id;type:uuid"`
	SubscriptionLabel *string         `gorm:"column:subscription_label"`
	StateVersion      int64           `gorm:"column:state_version;default:1"`
	ExpiresAt         time.Time       `gorm:"column:expires_at"`
	PaidAt            *time.Time      `gorm:"column:paid_at"`
	FulfilledAt       *time.Time      `gorm:"column:fulfilled_at"`
	CancelledAt       *time.Time      `gorm:"column:cancelled_at"`
	ExpiredAt         *time.Time      `gorm:"column:expired_at"`
	CancelReason      *string         `gorm:"column:cancel_reason"`
	// Channel 是销售渠道（00149）：retail 用户端与后台的普通订单；reseller 分销中心开的新购与续费（不收券、余额全额付、不计佣、不通知）；
	// shop 分销商分站上客户付款的新购与续费（00262，记在分销商名下，走渠道付款，开出分销订阅）
	Channel string `gorm:"column:channel"`
	// ShopCost 是分站单下单时的拿货价（00262，只有 shop 有）：利润 = 小计 − 拿货价，记成分销商的佣金
	ShopCost *decimal.Decimal `gorm:"column:shop_cost"`
	// Source、SourceDetail 是下单来源与明细（service/source.go）；记来源之前的历史单为空串
	Source       string    `gorm:"column:source"`
	SourceDetail string    `gorm:"column:source_detail"`
	CreatedAt    time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt    time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

// TableName 固定表名。
func (Order) TableName() string { return "orders" }

// Item 是 order_items 表的一行（只插不改）。PlanID 库里 NOT NULL：买套餐（新购、续费、叠加、换套餐）带价格档与周期，流量重置没有。
type Item struct {
	ID            uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	OrderID       uuid.UUID  `gorm:"column:order_id;type:uuid"`
	PriceID       *uuid.UUID `gorm:"column:price_id;type:uuid"`
	PlanID        *uuid.UUID `gorm:"column:plan_id;type:uuid"`
	PlanVersionID *uuid.UUID `gorm:"column:plan_version_id;type:uuid"`
	// NodeProductID、NodePriceID 是独立节点购买单的订单行：指向节点商品与下单时那一档价格，此时套餐相关列都为空
	NodeProductID *uuid.UUID `gorm:"column:node_product_id;type:uuid"`
	NodePriceID   *uuid.UUID `gorm:"column:node_price_id;type:uuid"`
	// BoostBytes 只在流量加油包单的订单行上有值：买下的流量字节数
	BoostBytes            *int64          `gorm:"column:boost_bytes"`
	SnapshotName          string          `gorm:"column:snapshot_name"`
	SnapshotPlanVersion   *int            `gorm:"column:snapshot_plan_version"`
	SnapshotInterval      *string         `gorm:"column:snapshot_interval"`
	SnapshotIntervalCount *int            `gorm:"column:snapshot_interval_count"`
	SnapshotEntitlements  string          `gorm:"column:snapshot_entitlements;type:jsonb"`
	SnapshotQuotas        string          `gorm:"column:snapshot_quotas;type:jsonb"`
	Quantity              int             `gorm:"column:quantity"`
	UnitAmount            decimal.Decimal `gorm:"column:unit_amount"`
	LineAmount            decimal.Decimal `gorm:"column:line_amount"`
	CreatedAt             time.Time       `gorm:"column:created_at;autoCreateTime"`
}

// TableName 固定表名。
func (Item) TableName() string { return "order_items" }

// Reservation 是 order_reservations 表的一行：每单一行。
type Reservation struct {
	ID            uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	OrderID       uuid.UUID  `gorm:"column:order_id;type:uuid"`
	UserID        uuid.UUID  `gorm:"column:user_id;type:uuid"`
	State         string     `gorm:"column:state"`
	ExpiresAt     time.Time  `gorm:"column:expires_at"`
	HeldAt        time.Time  `gorm:"column:held_at"`
	CapturedAt    *time.Time `gorm:"column:captured_at"`
	ReleasedAt    *time.Time `gorm:"column:released_at"`
	ReleaseReason *string    `gorm:"column:release_reason"`
	CreatedAt     time.Time  `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt     time.Time  `gorm:"column:updated_at;autoUpdateTime"`
}

// TableName 固定表名。
func (Reservation) TableName() string { return "order_reservations" }

// ReservationEvent 是 order_reservation_events 表的一行（只追加）。
type ReservationEvent struct {
	ID            uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	ReservationID uuid.UUID  `gorm:"column:reservation_id;type:uuid"`
	OrderID       uuid.UUID  `gorm:"column:order_id;type:uuid"`
	FromState     *string    `gorm:"column:from_state"`
	ToState       string     `gorm:"column:to_state"`
	EventKind     string     `gorm:"column:event_kind"`
	ActorKind     string     `gorm:"column:actor_kind"`
	ActorID       *uuid.UUID `gorm:"column:actor_id;type:uuid"`
	Reason        *string    `gorm:"column:reason"`
	OccurredAt    time.Time  `gorm:"column:occurred_at;autoCreateTime"`
}

// TableName 固定表名。
func (ReservationEvent) TableName() string { return "order_reservation_events" }

// LegacyOrder 是 legacy_orders 表的一行：迁入的旧系统历史订单，只读留档（迁移 00098）。
type LegacyOrder struct {
	ID               uuid.UUID       `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	Source           string          `gorm:"column:source"`
	SourceOrderID    int64           `gorm:"column:source_order_id"`
	TradeNo          string          `gorm:"column:trade_no"`
	UserID           uuid.UUID       `gorm:"column:user_id;type:uuid"`
	Kind             string          `gorm:"column:kind"`
	Status           string          `gorm:"column:status"`
	PlanName         *string         `gorm:"column:plan_name"`
	Period           string          `gorm:"column:period"`
	TotalAmount      decimal.Decimal `gorm:"column:total_amount"`
	DiscountAmount   decimal.Decimal `gorm:"column:discount_amount"`
	HandlingAmount   decimal.Decimal `gorm:"column:handling_amount"`
	BalanceAmount    decimal.Decimal `gorm:"column:balance_amount"`
	PaymentName      *string         `gorm:"column:payment_name"`
	CommissionAmount decimal.Decimal `gorm:"column:commission_amount"`
	ReferrerUserID   *uuid.UUID      `gorm:"column:referrer_user_id;type:uuid"`
	CreatedAt        time.Time       `gorm:"column:created_at"`
	PaidAt           *time.Time      `gorm:"column:paid_at"`
	ImportedAt       time.Time       `gorm:"column:imported_at;autoCreateTime"`
}

// TableName 固定表名。
func (LegacyOrder) TableName() string { return "legacy_orders" }

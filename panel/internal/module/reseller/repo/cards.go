package repo

// 分销礼品卡（reseller_cards，00231）：一张卡一对一绑一份分销订阅。

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/reseller/model"
)

// InsertCards 批量插入一批卡。
func (r *Repo) InsertCards(ctx context.Context, cards []model.Card) error {
	if len(cards) == 0 {
		return nil
	}
	return mapErr(r.d.Conn(ctx).Create(&cards).Error)
}

// CardByHash 按卡密摘要取一张卡；lock 时加行锁（兑换、重置用）。没有返回 false。
func (r *Repo) CardByHash(ctx context.Context, hash []byte, lock bool) (model.Card, bool, error) {
	var c model.Card
	q := r.d.Conn(ctx)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err := q.Where("code_hash = ?", hash).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Card{}, false, nil
	}
	if err != nil {
		return model.Card{}, false, mapErr(err)
	}
	return c, true, nil
}

// MarkCardRedeemed 把一张卡标成已兑换（只在还没兑换时生效），返回是否改到。
func (r *Repo) MarkCardRedeemed(ctx context.Context, id uuid.UUID, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Model(&model.Card{}).Where("id = ? AND redeemed_at IS NULL", id).Update("redeemed_at", at)
	return res.RowsAffected == 1, mapErr(res.Error)
}

// CardFilter 是分销中心卡列表的筛选。Redeemed 为 nil 不筛；BatchID 非 nil 只要这一批。
type CardFilter struct {
	Redeemed *bool
	BatchID  *uuid.UUID
	Limit    int
	Offset   int
}

// CardRow 是卡列表的一行（带总数）。
type CardRow struct {
	model.Card
	Total int `gorm:"column:total"`
}

// Cards 列 owner 名下的卡（新开的在前）。
func (r *Repo) Cards(ctx context.Context, owner uuid.UUID, f CardFilter) ([]CardRow, error) {
	q := r.d.Conn(ctx).Table("reseller_cards").Select("*, count(*) OVER () AS total").Where("reseller_id = ?", owner)
	if f.Redeemed != nil {
		if *f.Redeemed {
			q = q.Where("redeemed_at IS NOT NULL")
		} else {
			q = q.Where("redeemed_at IS NULL")
		}
	}
	if f.BatchID != nil {
		q = q.Where("batch_id = ?", *f.BatchID)
	}
	var rows []CardRow
	err := q.Order("created_at DESC, id DESC").Limit(f.Limit).Offset(f.Offset).Scan(&rows).Error
	return rows, mapErr(err)
}

// CardBatch 是开卡记录的一行：一批卡的时间、张数、单价与已兑换数。
type CardBatch struct {
	BatchID   uuid.UUID       `gorm:"column:batch_id"`
	CreatedAt time.Time       `gorm:"column:created_at"`
	Count     int             `gorm:"column:count"`
	Redeemed  int             `gorm:"column:redeemed"`
	UnitPrice decimal.Decimal `gorm:"column:unit_price"`
	PlanID    uuid.UUID       `gorm:"column:plan_id"`
	Total     int             `gorm:"column:total"`
}

// CardBatches 列 owner 的开卡记录（新的在前）。套餐取这批第一份订阅的套餐（同一批同一个套餐）。
func (r *Repo) CardBatches(ctx context.Context, owner uuid.UUID, limit, offset int) ([]CardBatch, error) {
	var rows []CardBatch
	err := r.d.Conn(ctx).Raw(`
		SELECT c.batch_id, min(c.created_at) AS created_at, count(*) AS count,
		       count(c.redeemed_at) AS redeemed, min(c.unit_price) AS unit_price,
		       (array_agg(s.plan_id ORDER BY c.id))[1] AS plan_id,
		       count(*) OVER () AS total
		  FROM reseller_cards c JOIN subscriptions s ON s.id = c.subscription_id
		 WHERE c.reseller_id = ?
		 GROUP BY c.batch_id
		 ORDER BY min(c.created_at) DESC, c.batch_id DESC
		 LIMIT ? OFFSET ?`, owner, limit, offset).Scan(&rows).Error
	return rows, mapErr(err)
}

// CardOfSubscription 取 owner 名下某份订阅绑的卡；没有返回 false。
func (r *Repo) CardOfSubscription(ctx context.Context, owner, subID uuid.UUID) (model.Card, bool, error) {
	var c model.Card
	err := r.d.Conn(ctx).Where("reseller_id = ? AND subscription_id = ?", owner, subID).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.Card{}, false, nil
	}
	if err != nil {
		return model.Card{}, false, mapErr(err)
	}
	return c, true, nil
}

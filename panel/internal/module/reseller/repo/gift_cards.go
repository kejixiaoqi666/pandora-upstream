package repo

// 分销礼品卡（00231）的读写。状态由时刻列推出：voided_at → 已退款，redeemed_at → 已兑换，revealed_at → 已取出，否则没取出。
// 取卡密、退款、兑换都先锁卡行（FOR UPDATE）再带旧状态条件改，三者在同一张卡上互斥。

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/reseller/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// 礼品卡的状态（列表筛选与对外字段）。
const (
	GiftStock    = "stock"
	GiftRevealed = "revealed"
	GiftRedeemed = "redeemed"
	GiftVoided   = "voided"
)

// giftStatusSQL 是列表和统计共用的状态表达式。
const giftStatusSQL = `CASE WHEN c.voided_at IS NOT NULL THEN 'voided' WHEN c.redeemed_at IS NOT NULL THEN 'redeemed'
	WHEN c.revealed_at IS NOT NULL THEN 'revealed' ELSE 'stock' END`

// InsertGiftCardBatch 插入一次开卡与这批卡。
func (r *Repo) InsertGiftCardBatch(ctx context.Context, b *model.GiftCardBatch, cards []model.GiftCard) error {
	if err := r.d.Conn(ctx).Create(b).Error; err != nil {
		return mapErr(err)
	}
	for i := range cards {
		cards[i].BatchID = b.ID
	}
	return mapErr(r.d.Conn(ctx).Omit("SubscriptionID").CreateInBatches(cards, 200).Error)
}

func (r *Repo) GiftBatch(ctx context.Context, c model.GiftCard) (model.GiftCardBatch, error) {
	var batch model.GiftCardBatch
	err := r.d.Conn(ctx).Where("id = ? AND reseller_id = ? AND pay_on_redeem", c.BatchID, c.ResellerID).Take(&batch).Error
	return batch, mapErr(err)
}

// LockGiftCards 按 id 升序锁住 owner 名下的这些卡（FOR UPDATE）；不是他的不在结果里。
func (r *Repo) LockGiftCards(ctx context.Context, owner uuid.UUID, ids []uuid.UUID) ([]model.GiftCard, error) {
	var out []model.GiftCard
	err := r.d.Conn(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("reseller_id = ? AND id IN ?", owner, ids).Order("id").Find(&out).Error
	return out, mapErr(err)
}

// LockGiftCardByCode 按卡密哈希锁住一张卡（FOR UPDATE）；没有回 false。
func (r *Repo) LockGiftCardByCode(ctx context.Context, hash []byte) (model.GiftCard, bool, error) {
	return r.giftCardBy(ctx, "code_hash = ?", hash, true)
}

// GiftCardByCode 按卡密哈希读一张卡（不加锁）；没有回 false。
func (r *Repo) GiftCardByCode(ctx context.Context, hash []byte) (model.GiftCard, bool, error) {
	return r.giftCardBy(ctx, "code_hash = ?", hash, false)
}

// GiftCardByHolder 按管理编号哈希读一张已兑换的卡；没有回 false。
func (r *Repo) GiftCardByHolder(ctx context.Context, hash []byte) (model.GiftCard, bool, error) {
	return r.giftCardBy(ctx, "holder_id_hash = ?", hash, false)
}

func (r *Repo) giftCardBy(ctx context.Context, cond string, arg []byte, lock bool) (model.GiftCard, bool, error) {
	q := r.d.Conn(ctx)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var c model.GiftCard
	err := q.Where(cond, arg).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.GiftCard{}, false, nil
	}
	if err != nil {
		return model.GiftCard{}, false, mapErr(err)
	}
	return c, true, nil
}

// MarkGiftCardsRevealed 给这些卡记下首次取出时刻（取出过的保留第一次），回实际记上的张数：
// 已兑换、已退款的不动、不计数，调用方据此发现锁之外状态变了。
func (r *Repo) MarkGiftCardsRevealed(ctx context.Context, ids []uuid.UUID, at time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE reseller_gift_cards SET revealed_at = COALESCE(revealed_at, ?)
		 WHERE id IN ? AND redeemed_at IS NULL AND voided_at IS NULL`, at, ids)
	return res.RowsAffected, mapErr(res.Error)
}

// VoidGiftCard 把一张没取出、没兑换的卡作废并清掉封存的卡密；状态已变回 false。
func (r *Repo) VoidGiftCard(ctx context.Context, id uuid.UUID, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE reseller_gift_cards SET voided_at = ?, code_sealed = NULL
		 WHERE id = ? AND (pay_on_redeem OR revealed_at IS NULL) AND redeemed_at IS NULL AND voided_at IS NULL`, at, id)
	return res.RowsAffected == 1, mapErr(res.Error)
}

// RedeemGiftCard 把一张已取出、没兑换、没退款的卡记成已兑换：写管理凭证、清掉封存的卡密；状态已变回 false。
func (r *Repo) RedeemGiftCard(ctx context.Context, card model.GiftCard, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE reseller_gift_cards
		   SET redeemed_at = ?, holder_id_hash = ?, holder_id_sealed = ?, holder_secret = ?, code_sealed = NULL,
		       subscription_id = ?, unit_price = ?, retry_hash = ?
		 WHERE id = ? AND revealed_at IS NOT NULL AND redeemed_at IS NULL AND voided_at IS NULL`,
		at, card.HolderIDHash, card.HolderIDSealed, card.HolderSecret, card.SubscriptionID, card.UnitPrice, card.RetryHash, card.ID)
	return res.RowsAffected == 1, mapErr(res.Error)
}

// GiftCardFilter 是分销商卡列表的筛选：Status 为空不筛；Tail 是卡号末尾（已规整成大写，1–4 个字符）。
type GiftCardFilter struct {
	Status string
	Tail   string
	Limit  int
	Offset int
}

// GiftCardRow 是卡列表的一行（带开卡批次的套餐）。
type GiftCardRow struct {
	ShopManaged    bool
	SubscriptionID *uuid.UUID
	PayOnRedeem    bool
	ID             uuid.UUID  `gorm:"column:id"`
	PlanID         uuid.UUID  `gorm:"column:plan_id"`
	CodeTail       string     `gorm:"column:code_tail"`
	Status         string     `gorm:"column:status"`
	CreatedAt      time.Time  `gorm:"column:created_at"`
	RevealedAt     *time.Time `gorm:"column:revealed_at"`
	RedeemedAt     *time.Time `gorm:"column:redeemed_at"`
	VoidedAt       *time.Time `gorm:"column:voided_at"`
	// UnitPrice 是开卡时这张的实付（退款原数退回）
	UnitPrice decimal.Decimal `gorm:"column:unit_price"`
	Total     int             `gorm:"column:total"`
}

// GiftCards 列 owner 名下的卡（新开的在前），走 reseller_gift_cards_owner_idx。
func (r *Repo) GiftCards(ctx context.Context, owner uuid.UUID, f GiftCardFilter) ([]GiftCardRow, error) {
	cond, args := "", []any{owner}
	if f.Status != "" {
		cond += " AND " + giftStatusSQL + " = ?"
		args = append(args, f.Status)
	}
	if f.Tail != "" {
		cond += ` AND c.code_tail LIKE ? ESCAPE '\'`
		args = append(args, "%"+db.EscapeLike(f.Tail))
	}
	args = append(args, f.Limit, f.Offset)
	var out []GiftCardRow
	err := r.d.Conn(ctx).Raw(`SELECT c.id, b.plan_id, c.pay_on_redeem, c.code_tail, `+giftStatusSQL+` AS status, c.created_at,
		       c.shop_managed, CASE WHEN c.shop_managed THEN c.subscription_id END AS subscription_id,
		       c.revealed_at, c.redeemed_at, c.voided_at, c.unit_price, count(*) OVER () AS total
		  FROM reseller_gift_cards c JOIN reseller_gift_card_batches b ON b.id = c.batch_id
		 WHERE c.reseller_id = ?`+cond+`
		 ORDER BY c.created_at DESC, c.id DESC LIMIT ? OFFSET ?`, args...).Scan(&out).Error
	if out == nil {
		out = []GiftCardRow{}
	}
	return out, mapErr(err)
}

// GiftCardCounts 是 owner 名下各状态的张数。
func (r *Repo) GiftCardCounts(ctx context.Context, owner uuid.UUID) (map[string]int, error) {
	var rows []struct {
		Status string `gorm:"column:status"`
		N      int    `gorm:"column:n"`
	}
	err := r.d.Conn(ctx).Raw(`SELECT `+giftStatusSQL+` AS status, count(*) AS n FROM reseller_gift_cards c
		 WHERE c.reseller_id = ? GROUP BY 1`, owner).Scan(&rows).Error
	out := map[string]int{GiftStock: 0, GiftRevealed: 0, GiftRedeemed: 0, GiftVoided: 0}
	for _, x := range rows {
		out[x.Status] = x.N
	}
	return out, mapErr(err)
}

// GiftCardBatchRow 是开卡记录的一行，带这批卡现在各状态的张数。
type GiftCardBatchRow struct {
	model.GiftCardBatch
	Stock    int `gorm:"column:stock"`
	Revealed int `gorm:"column:revealed"`
	Redeemed int `gorm:"column:redeemed"`
	Voided   int `gorm:"column:voided"`
	All      int `gorm:"column:all_count"`
}

// GiftCardBatches 列 owner 的开卡记录（新的在前）。
func (r *Repo) GiftCardBatches(ctx context.Context, owner uuid.UUID, limit, offset int) ([]GiftCardBatchRow, error) {
	var out []GiftCardBatchRow
	// 先按 reseller_gift_card_batches_owner_idx 取一页批次，再只对这一页数各状态
	err := r.d.Conn(ctx).Raw(`WITH page AS (
		  SELECT b.*, count(*) OVER () AS all_count FROM reseller_gift_card_batches b
		   WHERE b.reseller_id = ? ORDER BY b.created_at DESC, b.id DESC LIMIT ? OFFSET ?)
		SELECT p.*, s.stock, s.revealed, s.redeemed, s.voided
		  FROM page p
		  CROSS JOIN LATERAL (SELECT
		         count(*) FILTER (WHERE `+giftStatusSQL+` = 'stock') AS stock,
		         count(*) FILTER (WHERE `+giftStatusSQL+` = 'revealed') AS revealed,
		         count(*) FILTER (WHERE `+giftStatusSQL+` = 'redeemed') AS redeemed,
		         count(*) FILTER (WHERE `+giftStatusSQL+` = 'voided') AS voided
		    FROM reseller_gift_cards c WHERE c.batch_id = p.id) s
		 ORDER BY p.created_at DESC, p.id DESC`, owner, limit, offset).Scan(&out).Error
	if out == nil {
		out = []GiftCardBatchRow{}
	}
	return out, mapErr(err)
}

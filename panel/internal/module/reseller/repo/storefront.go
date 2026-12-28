package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/money"
)

// ErrStorefrontCode 是随机发的分站编号撞上了别人的（reseller_storefronts_code_key），换一个重来。
var ErrStorefrontCode = errors.New("reseller: 分站编号已被占用")

// Storefront 是 reseller_storefronts 的一行（分销商的分站，00262）。
type Storefront struct {
	Owner     uuid.UUID
	Code      string
	Title     string
	Enabled   bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// StorefrontPrice 是分站给一档价定的售价。
type StorefrontPrice struct {
	PriceID uuid.UUID
	Amount  decimal.Decimal
}

// Storefront 读 owner 的分站；还没开通过 ok 为 false。
func (r *Repo) Storefront(ctx context.Context, owner uuid.UUID) (Storefront, bool, error) {
	var row Storefront
	err := r.d.Conn(ctx).Raw(`SELECT * FROM reseller_storefronts WHERE owner = ?`, owner).Scan(&row).Error
	return row, row.Owner != uuid.Nil, mapErr(err)
}

// StorefrontByCode 按编号读分站（公开页用，走 code 的唯一索引）。
func (r *Repo) StorefrontByCode(ctx context.Context, code string) (Storefront, bool, error) {
	var row Storefront
	err := r.d.Conn(ctx).Raw(`SELECT * FROM reseller_storefronts WHERE code = ?`, code).Scan(&row).Error
	return row, row.Owner != uuid.Nil, mapErr(err)
}

// SaveStorefront 写分站名与开关；没有就按 code 建。返回有没有改动（同值不写）。调用方锁住分销商行。
func (r *Repo) SaveStorefront(ctx context.Context, owner uuid.UUID, code, title string, enabled bool) (bool, error) {
	res := r.d.Conn(ctx).Exec(`INSERT INTO reseller_storefronts (owner, code, title, enabled) VALUES (?, ?, ?, ?)
 ON CONFLICT (owner) DO UPDATE SET title = excluded.title, enabled = excluded.enabled, updated_at = now()
 WHERE reseller_storefronts.title <> excluded.title OR reseller_storefronts.enabled <> excluded.enabled`,
		owner, code, title, enabled)
	return res.RowsAffected > 0, mapErr(res.Error)
}

// StorefrontPrices 读 owner 分站的全部售价。
func (r *Repo) StorefrontPrices(ctx context.Context, owner uuid.UUID) ([]StorefrontPrice, error) {
	var rows []StorefrontPrice
	err := r.d.Conn(ctx).Raw(`SELECT price_id, amount FROM reseller_storefront_prices WHERE owner = ? ORDER BY price_id`, owner).Scan(&rows).Error
	return rows, mapErr(err)
}

// ReplaceStorefrontPrices 用 prices 整份换掉 owner 的售价（没列的删掉）。调用方锁住分销商行、已校验金额。
func (r *Repo) ReplaceStorefrontPrices(ctx context.Context, owner uuid.UUID, prices []StorefrontPrice) error {
	q := r.d.Conn(ctx)
	if err := q.Exec(`DELETE FROM reseller_storefront_prices WHERE owner = ?`, owner).Error; err != nil {
		return mapErr(err)
	}
	for _, p := range prices {
		if err := money.Check(p.Amount); err != nil {
			return err
		}
	}
	if len(prices) == 0 {
		return nil
	}
	rows := make([]map[string]any, len(prices))
	for i, p := range prices {
		rows[i] = map[string]any{"owner": owner, "price_id": p.PriceID, "amount": p.Amount}
	}
	return mapErr(q.Table("reseller_storefront_prices").Create(rows).Error)
}

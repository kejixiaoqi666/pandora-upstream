package repo

// 独立节点商品（node_products、node_product_prices 表，2026-11-12 从 node 迁来）的数据访问层。
// 不连 nodes 表：节点名与能不能卖由 service 经 node 的端口批量取。

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

var (
	// ErrNodeProductExists 表示这个节点已经有在售商品（同套餐或旧商品的在售唯一索引）。
	ErrNodeProductExists = errors.New("catalog: 这个节点已经有在售的商品")
	// ErrNodePriceExists 表示同一周期已有在售价格档（node_product_prices_active_uidx）。
	ErrNodePriceExists = errors.New("catalog: 同一周期已有在售价格")
	// ErrNodeProductCheck 表示商品或价格数据不满足库 CHECK 约束。
	ErrNodeProductCheck = errors.New("catalog: 商品数据不满足库约束")
)

var nodeProductErrs = db.ConstraintErrors{
	ByCode: map[string]error{db.CodeCheck: ErrNodeProductCheck},
	ByName: map[string]error{
		"node_products_active_plan_node_uidx":   ErrNodeProductExists,
		"node_products_active_legacy_node_uidx": ErrNodeProductExists,
		"node_product_prices_active_uidx":       ErrNodePriceExists,
	},
}

// ListNodeProducts 列出全部商品（含已下架的），在售在前、排序值小的在前。永不为 nil。
func (r *Repo) ListNodeProducts(ctx context.Context) ([]model.NodeProduct, error) {
	var out []model.NodeProduct
	if err := r.d.Conn(ctx).Raw(
		`SELECT * FROM node_products ORDER BY (status = 'active') DESC, sort_order, created_at DESC, id`).Scan(&out).Error; err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.NodeProduct{}
	}
	return out, nil
}

// NodeProductByID 取一个商品；lock 加行锁。没有返回 false。
func (r *Repo) NodeProductByID(ctx context.Context, id uuid.UUID, lock Lock) (model.NodeProduct, bool, error) {
	var out []model.NodeProduct
	if err := r.d.Conn(ctx).Raw(`SELECT * FROM node_products WHERE id = ?`+lock.suffix(), id).Scan(&out).Error; err != nil || len(out) == 0 {
		return model.NodeProduct{}, false, err
	}
	return out[0], true, nil
}

// NodeProductByPrice 按价格档 id 取它所属的商品与这一档；lock 锁商品行。没有返回 false。
func (r *Repo) NodeProductByPrice(ctx context.Context, priceID uuid.UUID, lock Lock) (model.NodeProduct, model.NodeProductPrice, bool, error) {
	var price model.NodeProductPrice
	if err := r.d.Conn(ctx).Raw(`SELECT * FROM node_product_prices WHERE id = ?`, priceID).Scan(&price).Error; err != nil {
		return model.NodeProduct{}, model.NodeProductPrice{}, false, err
	}
	if price.ID == uuid.Nil {
		return model.NodeProduct{}, model.NodeProductPrice{}, false, nil
	}
	p, ok, err := r.NodeProductByID(ctx, price.ProductID, lock)
	return p, price, ok, err
}

// InsertNodeProduct 新增商品。这个节点已有在售商品返回 ErrNodeProductExists。
func (r *Repo) InsertNodeProduct(ctx context.Context, p *model.NodeProduct) error {
	return nodeProductErrs.Map(r.d.Conn(ctx).Create(p).Error)
}

// UpdateNodeProduct 改商品的可编辑列并把 row_version 加一；只改 row_version = expected 的行，返回是否改到。
func (r *Repo) UpdateNodeProduct(ctx context.Context, id uuid.UUID, expected int64, fields map[string]any) (bool, error) {
	fields["row_version"] = expected + 1
	fields["updated_at"] = time.Now()
	res := r.d.Conn(ctx).Model(&model.NodeProduct{}).Where("id = ? AND row_version = ?", id, expected).Updates(fields)
	return res.RowsAffected == 1, nodeProductErrs.Map(res.Error)
}

// NodePricesByProducts 取这些商品的全部价格档（含已归档）：商品 id → 价格档，在售在前、按周期长短排。
func (r *Repo) NodePricesByProducts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]model.NodeProductPrice, error) {
	out := map[uuid.UUID][]model.NodeProductPrice{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []model.NodeProductPrice
	err := r.d.Conn(ctx).Raw(`
		SELECT * FROM node_product_prices WHERE product_id IN ?
		 ORDER BY product_id, (status = 'active') DESC, billing_interval DESC, interval_count, created_at`, ids).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, p := range rows {
		out[p.ProductID] = append(out[p.ProductID], p)
	}
	return out, nil
}

// InsertNodePrice 新增一档价格，写前 money.Check（service 已挡多于两位小数与超上限的金额，这里是统一的兜底）。
// 同一周期已有在售档返回 ErrNodePriceExists。
func (r *Repo) InsertNodePrice(ctx context.Context, p *model.NodeProductPrice) error {
	if err := money.Check(p.UnitAmount); err != nil {
		return err
	}
	return nodeProductErrs.Map(r.d.Conn(ctx).Create(p).Error)
}

// ArchiveNodePrice 把一档在售价格归档（订单行引用它，不能删）。
func (r *Repo) ArchiveNodePrice(ctx context.Context, id uuid.UUID, now time.Time) error {
	return r.d.Conn(ctx).Exec(
		`UPDATE node_product_prices SET status = 'archived', archived_at = ? WHERE id = ? AND status = 'active'`, now, id).Error
}

// NodeProductPlans 是这个节点挂过的商品所属的套餐（含已下架的商品，去重）；open 为真表示没有商品、或有没挂套餐的旧商品，
// 此时不限套餐。改绑时判「只能绑同一个套餐的订阅」用。
func (r *Repo) NodeProductPlans(ctx context.Context, nodeID uuid.UUID) (plans []uuid.UUID, open bool, err error) {
	var rows []struct{ PlanID *uuid.UUID }
	if err := r.d.Conn(ctx).Raw(`SELECT DISTINCT plan_id FROM node_products WHERE node_id = ?`, nodeID).Scan(&rows).Error; err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, true, nil
	}
	for _, row := range rows {
		if row.PlanID == nil {
			open = true
			continue
		}
		plans = append(plans, *row.PlanID)
	}
	return plans, open, nil
}

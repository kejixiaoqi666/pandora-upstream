package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/aegispanel/aegis/internal/module/order/model"
)

// CreateOrder 插入订单（八个金额字段先过 checkMoney），并回填 id、时间戳。
func (r *Repo) CreateOrder(ctx context.Context, o *model.Order) error {
	if err := checkMoney(
		o.SubtotalAmount, o.DiscountAmount, o.ProrationCreditAmount, o.WaivedAmount,
		o.TotalAmount, o.BalanceApplied, o.PayableAmount, o.PaidAmount,
	); err != nil {
		return err
	}
	if o.ShopCost != nil {
		if err := checkMoney(*o.ShopCost); err != nil {
			return err
		}
	}
	if err := r.d.Conn(ctx).Create(o).Error; err != nil {
		return mapErr(err)
	}
	return nil
}

// OrderByID 按 id 读订单（可加行锁）；不存在返回 false。
func (r *Repo) OrderByID(ctx context.Context, id uuid.UUID, lock Lock) (model.Order, bool, error) {
	var o model.Order
	err := r.d.Conn(ctx).Raw("SELECT * FROM orders WHERE id = ?"+lock.suffix(), id).Scan(&o).Error
	if err != nil {
		return model.Order{}, false, mapErr(err)
	}
	if o.ID == uuid.Nil {
		return model.Order{}, false, nil
	}
	return o, true, nil
}

// PendingOrdersForUser 按 id 升序锁住一个用户的全部待付订单（FOR NO KEY UPDATE），注销账号时逐张释放。
func (r *Repo) PendingOrdersForUser(ctx context.Context, userID uuid.UUID) ([]model.Order, error) {
	var rows []model.Order
	err := r.d.Conn(ctx).Raw(
		"SELECT * FROM orders WHERE user_id = ? AND status = 'pending_payment' ORDER BY id FOR NO KEY UPDATE", userID,
	).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return rows, nil
}

// OrderForUser 按 id 与用户读订单（可加行锁）；不存在或不属于该用户返回 false。分站单（客户在分销商分站上下的、记在他名下）不算他自己的单。
func (r *Repo) OrderForUser(ctx context.Context, id, userID uuid.UUID, lock Lock) (model.Order, bool, error) {
	var o model.Order
	err := r.d.Conn(ctx).Raw(
		"SELECT * FROM orders WHERE id = ? AND user_id = ? AND channel <> 'shop'"+lock.suffix(),
		id, userID,
	).Scan(&o).Error
	if err != nil {
		return model.Order{}, false, mapErr(err)
	}
	if o.ID == uuid.Nil {
		return model.Order{}, false, nil
	}
	return o, true, nil
}

// OrdersByIDs 批量读订单（不加锁、不保证顺序）。
func (r *Repo) OrdersByIDs(ctx context.Context, ids []uuid.UUID) ([]model.Order, error) {
	if len(ids) == 0 {
		return []model.Order{}, nil
	}
	var out []model.Order
	err := r.d.Conn(ctx).Where("id IN ?", ids).Find(&out).Error
	return out, mapErr(err)
}

// UpdateOrder 带旧状态条件更新订单若干列（paid_amount 须为 decimal.Decimal 且过 money.Check）；
// 自动写入 updated_at 与 state_version+1；返回是否恰好改到一行。
func (r *Repo) UpdateOrder(ctx context.Context, id uuid.UUID, fromStatus string, cols map[string]any) (bool, error) {
	if v, ok := cols["paid_amount"]; ok {
		d, isDec := v.(decimal.Decimal)
		if !isDec {
			return false, fmt.Errorf("order: paid_amount 必须是 decimal.Decimal，得到 %T", v)
		}
		if err := checkMoney(d); err != nil {
			return false, err
		}
	}
	cols["updated_at"] = now()
	cols["state_version"] = gorm.Expr("state_version + 1")
	res := r.d.Conn(ctx).Model(&model.Order{}).
		Where("id = ? AND status = ?", id, fromStatus).Updates(cols)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// PendingNewOrderForPlan 找用户在某套餐下最近一笔待支付的新购单。
func (r *Repo) PendingNewOrderForPlan(ctx context.Context, userID, planID uuid.UUID) (model.Order, bool, error) {
	var o model.Order
	err := r.d.Conn(ctx).Raw(`
SELECT * FROM orders
 WHERE kind = 'new' AND status = 'pending_payment' AND user_id = ? AND channel <> 'shop'
   AND EXISTS (SELECT 1 FROM order_items oi WHERE oi.order_id = orders.id AND oi.plan_id = ?)
 ORDER BY created_at DESC
 LIMIT 1`, userID, planID).Scan(&o).Error
	if err != nil {
		return model.Order{}, false, mapErr(err)
	}
	if o.ID == uuid.Nil {
		return model.Order{}, false, nil
	}
	return o, true, nil
}

// OrderedSince 报告该用户在 since 之后（含）有没有建过没关掉（待付、已付、已开通）的同款单：subID 为 nil 时看同套餐的新购，
// 否则看这一份的续费、换套餐、叠加。迟到款自动重买前防重复用；走 orders_user_idx。
func (r *Repo) OrderedSince(ctx context.Context, userID, planID uuid.UUID, subID *uuid.UUID, since time.Time) (bool, error) {
	var found bool
	var err error
	if subID == nil {
		err = r.d.Conn(ctx).Raw(`
SELECT EXISTS (
  SELECT 1 FROM orders o
   WHERE o.user_id = ? AND o.created_at >= ? AND o.kind = 'new'
     AND o.status IN ('pending_payment', 'paid', 'fulfilled')
     AND EXISTS (SELECT 1 FROM order_items oi WHERE oi.order_id = o.id AND oi.plan_id = ?))`,
			userID, since, planID).Scan(&found).Error
	} else {
		err = r.d.Conn(ctx).Raw(`
SELECT EXISTS (
  SELECT 1 FROM orders o
   WHERE o.user_id = ? AND o.created_at >= ? AND o.subscription_id = ?
     AND o.kind IN ('renewal', 'upgrade', 'stack')
     AND o.status IN ('pending_payment', 'paid', 'fulfilled'))`,
			userID, since, *subID).Scan(&found).Error
	}
	if err != nil {
		return false, mapErr(err)
	}
	return found, nil
}

// OpenChangeOrder 找该订阅最近一张未完结（待付或已付未履约）的续费、叠加或换套餐单；库里唯一索引保证至多一张。
func (r *Repo) OpenChangeOrder(ctx context.Context, subscriptionID uuid.UUID) (model.Order, bool, error) {
	var o model.Order
	err := r.d.Conn(ctx).Raw(`
SELECT * FROM orders
 WHERE subscription_id = ?
   AND kind IN ('renewal', 'upgrade', 'stack')
   AND status IN ('pending_payment', 'paid')
 ORDER BY created_at DESC
 LIMIT 1`, subscriptionID).Scan(&o).Error
	if err != nil {
		return model.Order{}, false, mapErr(err)
	}
	if o.ID == uuid.Nil {
		return model.Order{}, false, nil
	}
	return o, true, nil
}

// OpenChangeSubscriptions 是 subIDs 里挂着未完结续费、叠加或换套餐单的订阅（OpenChangeOrder 的批量版，报价与开单预览用）。
func (r *Repo) OpenChangeSubscriptions(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := make(map[uuid.UUID]bool, len(subIDs))
	if len(subIDs) == 0 {
		return out, nil
	}
	rows, err := r.d.Conn(ctx).Raw(`
SELECT DISTINCT subscription_id FROM orders
 WHERE subscription_id IN ?
   AND kind IN ('renewal', 'upgrade', 'stack')
   AND status IN ('pending_payment', 'paid')`, subIDs).Rows()
	if err != nil {
		return nil, mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, mapErr(err)
		}
		out[id] = true
	}
	return out, mapErr(rows.Err())
}

// HasPaidOrder 判断用户有没有付过钱的订单（已支付或已履约、应付大于 0；余额全额付的单应付为 0，不算）。
func (r *Repo) HasPaidOrder(ctx context.Context, userID uuid.UUID) (bool, error) {
	var ok bool
	err := r.d.Conn(ctx).Raw(`
SELECT EXISTS (SELECT 1 FROM orders
 WHERE user_id = ? AND channel <> 'shop'
   AND status IN ('paid', 'fulfilled')
   AND payable_amount > 0)`, userID).Scan(&ok).Error
	if err != nil {
		return false, mapErr(err)
	}
	return ok, nil
}

// ExpiryCandidates 扫描已到期的 held 预留对应、仍待支付的订单 id（SKIP LOCKED）。
func (r *Repo) ExpiryCandidates(ctx context.Context, at time.Time, limit int) ([]uuid.UUID, error) {
	var rows []struct{ OrderID uuid.UUID }
	err := r.d.Conn(ctx).Raw(`
SELECT r.order_id FROM order_reservations r
 JOIN orders o ON o.id = r.order_id
 WHERE r.state = 'held' AND r.expires_at <= ? AND o.status = 'pending_payment'
 ORDER BY r.expires_at, r.id
 LIMIT ?
 FOR UPDATE OF o SKIP LOCKED`, at, limit).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.OrderID)
	}
	return ids, nil
}

// PaidUsersAmong 从给定的用户里挑出付过钱的（口径同 HasPaidOrder），一条 SQL。
func (r *Repo) PaidUsersAmong(ctx context.Context, userIDs []uuid.UUID) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.d.Conn(ctx).Raw(`
SELECT DISTINCT user_id FROM orders
 WHERE user_id = ANY(CAST(? AS uuid[]))
   AND status IN ('paid', 'fulfilled')
   AND payable_amount > 0`, uuidArray(userIDs)).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// PendingNodeOrder 找用户在某个节点商品下最近一笔待支付的节点购买单。
func (r *Repo) PendingNodeOrder(ctx context.Context, userID, productID uuid.UUID) (model.Order, bool, error) {
	var o model.Order
	err := r.d.Conn(ctx).Raw(`
SELECT * FROM orders
 WHERE kind = 'node' AND status = 'pending_payment' AND user_id = ?
   AND EXISTS (SELECT 1 FROM order_items oi WHERE oi.order_id = orders.id AND oi.node_product_id = ?)
 ORDER BY created_at DESC
 LIMIT 1`, userID, productID).Scan(&o).Error
	if err != nil {
		return model.Order{}, false, mapErr(err)
	}
	if o.ID == uuid.Nil {
		return model.Order{}, false, nil
	}
	return o, true, nil
}

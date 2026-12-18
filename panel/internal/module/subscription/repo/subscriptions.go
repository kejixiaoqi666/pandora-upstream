package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// now 返回写库用的当前时刻（UTC、截到微秒）。
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// CreateSubscription 插入一份订阅（金额先过 money.Check），并回填库里生成的列（id、proxy_uuid、node_uid、时间戳）。
func (r *Repo) CreateSubscription(ctx context.Context, s *model.Subscription) error {
	if err := money.Check(s.SnapshotAmount); err != nil {
		return err
	}
	conn := r.d.Conn(ctx)
	if err := conn.Create(s).Error; err != nil {
		return mapErr(err)
	}
	return mapErr(conn.Raw("SELECT * FROM subscriptions WHERE id = ?", s.ID).Scan(s).Error)
}

// SubscriptionByID 按 id 读一份订阅（可加行锁）；不存在返回 false。
func (r *Repo) SubscriptionByID(ctx context.Context, id uuid.UUID, lock Lock) (model.Subscription, bool, error) {
	var s model.Subscription
	err := r.d.Conn(ctx).Raw("SELECT * FROM subscriptions WHERE id = ?"+lock.suffix(), id).Scan(&s).Error
	if err != nil {
		return model.Subscription{}, false, mapErr(err)
	}
	if s.ID == uuid.Nil {
		return model.Subscription{}, false, nil
	}
	return s, true, nil
}

// SubscriptionsByIDs 批量读订阅（不加锁、不保证顺序）。
func (r *Repo) SubscriptionsByIDs(ctx context.Context, ids []uuid.UUID) ([]model.Subscription, error) {
	if len(ids) == 0 {
		return []model.Subscription{}, nil
	}
	var out []model.Subscription
	err := r.d.Conn(ctx).Where("id IN ?", ids).Find(&out).Error
	return out, mapErr(err)
}

// SubscriptionsByUsers 批量读一组用户自己用的订阅（不含分销订阅），按用户、创建时间倒序。
func (r *Repo) SubscriptionsByUsers(ctx context.Context, userIDs []uuid.UUID) ([]model.Subscription, error) {
	if len(userIDs) == 0 {
		return []model.Subscription{}, nil
	}
	var out []model.Subscription
	err := r.d.Conn(ctx).Where("user_id IN ? AND NOT reseller", userIDs).
		Order("user_id, created_at DESC, id DESC").Find(&out).Error
	return out, mapErr(err)
}

// UserSubRef 是一份订阅与它的主人。
type UserSubRef struct {
	ID     uuid.UUID `gorm:"column:id"`
	UserID uuid.UUID `gorm:"column:user_id"`
}

// ActiveSubsByUsers 批量取一组用户自己用的、生效中（active）的订阅 id（不含分销订阅）。走 subscriptions 的 user_id 索引。
func (r *Repo) ActiveSubsByUsers(ctx context.Context, userIDs []uuid.UUID) ([]UserSubRef, error) {
	if len(userIDs) == 0 {
		return []UserSubRef{}, nil
	}
	var out []UserSubRef
	err := r.d.Conn(ctx).Raw(`SELECT id, user_id FROM subscriptions WHERE user_id = ANY(?) AND status = 'active' AND NOT reseller`,
		uuidArray(userIDs)).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// SubscriptionsByUserPlan 读一个用户在某个套餐下自己用的订阅（不含分销订阅），创建时间倒序。
func (r *Repo) SubscriptionsByUserPlan(ctx context.Context, userID, planID uuid.UUID) ([]model.Subscription, error) {
	var out []model.Subscription
	err := r.d.Conn(ctx).Where("user_id = ? AND plan_id = ? AND NOT reseller", userID, planID).
		Order("created_at DESC, id DESC").Find(&out).Error
	return out, mapErr(err)
}

// AllSubscriptionIDsByUser 读一个用户名下的全部订阅 id（含分销订阅），按 id 升序（注销账号时按这个顺序锁，防死锁）。
func (r *Repo) AllSubscriptionIDsByUser(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.d.Conn(ctx).Model(&model.Subscription{}).Where("user_id = ?", userID).Order("id").Pluck("id", &out).Error
	return out, mapErr(err)
}

// UpdateSubscription 带旧状态条件更新订阅的若干列（含 snapshot_amount 时先过 money.Check）；返回是否恰好改到一行。
func (r *Repo) UpdateSubscription(ctx context.Context, id uuid.UUID, fromStatus string, cols map[string]any) (bool, error) {
	if v, ok := cols["snapshot_amount"]; ok {
		d, isDec := v.(decimal.Decimal)
		if !isDec {
			return false, fmt.Errorf("subscription: snapshot_amount 必须是 decimal.Decimal，得到 %T", v)
		}
		if err := money.Check(d); err != nil {
			return false, err
		}
	}
	cols["updated_at"] = now()
	res := r.d.Conn(ctx).Model(&model.Subscription{}).
		Where("id = ? AND status = ?", id, fromStatus).Updates(cols)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// SetLabel 改订阅的备注名（nil 清空）。撞同一用户的备注名唯一索引时只回滚这一步并返回 false；
// 订阅不存在或不属于该用户也返回 false。只在事务里调用。
func (r *Repo) SetLabel(ctx context.Context, id, userID uuid.UUID, label *string) (bool, error) {
	conn := r.d.Conn(ctx)
	const sp = "sub_label"
	if err := conn.SavePoint(sp).Error; err != nil {
		return false, err
	}
	res := conn.Model(&model.Subscription{}).Where("id = ? AND user_id = ?", id, userID).
		Updates(map[string]any{"label": label, "updated_at": now()})
	if res.Error != nil {
		// 这条 UPDATE 只改 label 与 updated_at，唯一冲突只可能来自同一用户的备注名唯一索引。
		if isDuplicate(res.Error) {
			if err := conn.RollbackTo(sp).Error; err != nil {
				return false, err
			}
			return false, nil
		}
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// SubscriptionByLabel 找同一用户下备注名相同（不分大小写）的另一份订阅。
func (r *Repo) SubscriptionByLabel(ctx context.Context, userID uuid.UUID, label string, excludeID uuid.UUID) (model.Subscription, bool, error) {
	var s model.Subscription
	err := r.d.Conn(ctx).Raw(
		"SELECT * FROM subscriptions WHERE user_id = ? AND id <> ? AND lower(label) = lower(?) LIMIT 1",
		userID, excludeID, label,
	).Scan(&s).Error
	if err != nil {
		return model.Subscription{}, false, mapErr(err)
	}
	if s.ID == uuid.Nil {
		return model.Subscription{}, false, nil
	}
	return s, true, nil
}

// InsertEvent 追加一条订阅事件。
func (r *Repo) InsertEvent(ctx context.Context, e *model.Event) error {
	return mapErr(r.d.Conn(ctx).Create(e).Error)
}

// InsertCredential 插入一条订阅链接凭据。
func (r *Repo) InsertCredential(ctx context.Context, c *model.Credential) error {
	return mapErr(r.d.Conn(ctx).Create(c).Error)
}

// PeriodOrderIDsBySubscriptions 批量读订阅本周期的付费来源订单：每份订阅最近一次让周期重新起算的事件（开通、换套餐、
// payload.restart 为真的续期或延期，即过期后续回、救回）及其之后的开通、续期、换套餐事件上挂的订单，按事件先后。
// 重起只认 payload.restart：到期前下单、回调晚到的续费接在原到期之后，不重起，但事件的 from_status 可能已是 expired。
// 事件按 id（uuidv7，插入有序）排：同一订阅的事件由订阅行锁串行写入，插入顺序就是发生顺序（occurred_at 是事务开始时刻，
// 等锁的事务会比先提交的还早，不能用它排）。没有订单的订阅不在结果里。用 Rows 逐行读：GORM 的 Scan 读不进 uuid 切片。
func (r *Repo) PeriodOrderIDsBySubscriptions(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	out := make(map[uuid.UUID][]uuid.UUID, len(subIDs))
	if len(subIDs) == 0 {
		return out, nil
	}
	rows, err := r.d.Conn(ctx).Raw(`
		WITH restart AS (
			SELECT DISTINCT ON (subscription_id) subscription_id, id
			  FROM subscription_events
			 WHERE subscription_id IN ?
			   AND (event_type IN ('activated', 'plan_changed')
			        OR (event_type IN ('renewed', 'extended') AND payload->>'restart' = 'true'))
			 ORDER BY subscription_id, id DESC
		)
		SELECT e.subscription_id, e.order_id
		  FROM subscription_events e
		  JOIN restart r ON r.subscription_id = e.subscription_id AND e.id >= r.id
		 WHERE e.subscription_id IN ?
		   AND e.event_type IN ('activated', 'renewed', 'plan_changed')
		   AND e.order_id IS NOT NULL
		 ORDER BY e.subscription_id, e.id`, subIDs, subIDs).Rows()
	if err != nil {
		return nil, mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var subID, orderID uuid.UUID
		if err := rows.Scan(&subID, &orderID); err != nil {
			return nil, mapErr(err)
		}
		out[subID] = append(out[subID], orderID)
	}
	return out, mapErr(rows.Err())
}

// ImportedSubscriptions 批量判断订阅本周期是不是从旧站迁入的：最近一次让周期重新起算的事件是带 import 标记的开通。
// 迁入后换过套餐、过期续回（周期已按本站订单重起）的不算。没有事件的订阅不在结果里。
func (r *Repo) ImportedSubscriptions(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := make(map[uuid.UUID]bool, len(subIDs))
	if len(subIDs) == 0 {
		return out, nil
	}
	rows, err := r.d.Conn(ctx).Raw(`
		SELECT DISTINCT ON (subscription_id) subscription_id,
		       (event_type = 'activated' AND payload->>'import' IS NOT NULL)
		  FROM subscription_events
		 WHERE subscription_id IN ?
		   AND (event_type IN ('activated', 'plan_changed')
		        OR (event_type IN ('renewed', 'extended') AND payload->>'restart' = 'true'))
		 ORDER BY subscription_id, id DESC`, subIDs).Rows()
	if err != nil {
		return nil, mapErr(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var subID uuid.UUID
		var imported bool
		if err := rows.Scan(&subID, &imported); err != nil {
			return nil, mapErr(err)
		}
		out[subID] = imported
	}
	return out, mapErr(rows.Err())
}

// HasLiveNonTrialSubscription 报告用户在 now 时刻是否有一份生效中、且不是注册试用发的订阅
// （status='active'、current_period_end > now、没关续费窗口，口径同 service.StateAt 的 StateLive；
// 注册试用发的那份记在 subscription_trials.subscription_id，续过费 id 也不变，同样不算）。
// 给订阅域名探测当门槛：开了注册试用时每个新账号都有一份生效订阅，不排除试用等于没有门槛。
func (r *Repo) HasLiveNonTrialSubscription(ctx context.Context, userID uuid.UUID, now time.Time) (bool, error) {
	var ok bool
	err := r.d.Conn(ctx).Raw(
		`SELECT EXISTS (
		   SELECT 1 FROM subscriptions s
		    WHERE s.user_id = ? AND s.status = 'active' AND s.current_period_end > ? AND s.renewal_closed_at IS NULL
		      AND NOT EXISTS (SELECT 1 FROM subscription_trials t WHERE t.subscription_id = s.id))`,
		userID, now,
	).Scan(&ok).Error
	return ok, mapErr(err)
}

// PurgeHoldingCounts 是这个用户名下还在生效的分销订阅份数（与 service.StateAt 的 live 同口径：没关续费窗口、active，
// 待激活或期末在 now 之后），与还有效的付费节点授权条数（有购买单 order_id、active、长期或没到期）。一条 SQL。
func (r *Repo) PurgeHoldingCounts(ctx context.Context, userID uuid.UUID, now time.Time) (resellerLive, paidGrants int64, err error) {
	var row struct {
		ResellerLive int64 `gorm:"column:reseller_live"`
		PaidGrants   int64 `gorm:"column:paid_grants"`
	}
	err = r.d.Conn(ctx).Raw(`
		SELECT (SELECT count(*) FROM subscriptions
		         WHERE user_id = ? AND reseller AND renewal_closed_at IS NULL AND status = 'active'
		           AND (activation_pending OR current_period_end > ?)) AS reseller_live,
		       (SELECT count(*) FROM node_grants
		         WHERE user_id = ? AND status = 'active' AND order_id IS NOT NULL
		           AND (expires_at IS NULL OR expires_at > ?)) AS paid_grants`,
		userID, now, userID, now).Scan(&row).Error
	return row.ResellerLive, row.PaidGrants, mapErr(err)
}

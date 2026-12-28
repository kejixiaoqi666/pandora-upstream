package repo

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
)

// PullRow 是订阅拉取按令牌哈希一次读到的东西：凭据、订阅、本期流量配额与挂在这一份上的流量包余量。
type PullRow struct {
	CredentialID     uuid.UUID  `gorm:"column:credential_id"`
	TokenHash        []byte     `gorm:"column:token_hash"`
	CredentialStatus string     `gorm:"column:credential_status"`
	GraceUntil       *time.Time `gorm:"column:grace_until"`
	SubscriptionID   uuid.UUID  `gorm:"column:subscription_id"`
	UserID           uuid.UUID  `gorm:"column:user_id"`
	PlanID           uuid.UUID  `gorm:"column:plan_id"`
	PlanVersionID    uuid.UUID  `gorm:"column:plan_version_id"`
	ProxyUUID        uuid.UUID  `gorm:"column:proxy_uuid"`
	NodeUID          int64      `gorm:"column:node_uid"`
	Status           string     `gorm:"column:status"`
	PeriodEnd        time.Time  `gorm:"column:period_end"`
	Permanent        bool       `gorm:"column:permanent"`
	RenewalClosedAt  *time.Time `gorm:"column:renewal_closed_at"`
	Label            *string    `gorm:"column:label"`
	// Reseller、ActivationPending 见 model.Subscription：分销订阅换配置名、不出主域名，待激活的第一次拉取时激活
	Reseller          bool   `gorm:"column:reseller"`
	ActivationPending bool   `gorm:"column:activation_pending"`
	TrafficLimit      *int64 `gorm:"column:traffic_limit"`
	TrafficConsumed   *int64 `gorm:"column:traffic_consumed"`
	// TrafficPeriodStart 是同一行配额的周期起点；没有配额行为 nil。导入页的均速线用它
	TrafficPeriodStart *time.Time `gorm:"column:traffic_period_start"`
	// TrafficPeriodEnd 是同一行配额的周期末（下次重置时刻）；没有配额行或 total 类为 nil。信息节点的「距下次重置」用它
	TrafficPeriodEnd *time.Time `gorm:"column:traffic_period_end"`
	// TrafficBonus 是同一行配额上送的量（bonus_value）；没有配额行为 nil
	TrafficBonus *int64 `gorm:"column:traffic_bonus"`
	// ImportOpenUntil 是这条凭据的导入窗口关到什么时候（订阅导入限时，迁移 00221）；nil 表示没开
	ImportOpenUntil *time.Time `gorm:"column:import_open_until"`
	// PausedBy 非空是暂停中（system / reseller / admin，迁移 00222）：拉取回暂停提示节点
	PausedBy *string `gorm:"column:paused_by"`
}

// PullByTokenHash 按令牌哈希读拉取所需的一行；没有返回 false。
// 流量配额取本期窗口里最紧的限量行（余量最小）；窗口里全是不限量行时取到 NULL 上限，按不限显示。
// 同一行的周期末顺带取出（信息节点的「距下次重置」），不另查一次。
func (r *Repo) PullByTokenHash(ctx context.Context, hash []byte, now time.Time) (PullRow, bool, error) {
	var row PullRow
	err := r.d.Conn(ctx).Raw(`
		SELECT sc.id AS credential_id,
		       sc.token_hash,
		       sc.status AS credential_status,
		       sc.grace_until,
		       sc.import_open_until,
		       s.id AS subscription_id,
		       s.user_id,
		       s.plan_id,
		       s.plan_version_id,
		       s.proxy_uuid,
		       s.node_uid,
		       s.status AS status,
		       s.current_period_end AS period_end,
		       s.permanent,
		       s.renewal_closed_at,
		       s.label,
		       s.reseller,
		       s.activation_pending, s.paused_by,
		       q.limit_value AS traffic_limit,
		       q.consumed AS traffic_consumed,
		       q.period_start AS traffic_period_start,
		       q.period_end AS traffic_period_end,
		       q.bonus_value AS traffic_bonus
		  FROM subscription_credentials sc
		  JOIN subscriptions s ON s.id = sc.subscription_id
		  LEFT JOIN LATERAL (
			SELECT qb.limit_value, qb.bonus_value, qb.consumed, qb.period_start, qb.period_end
			  FROM quota_balances qb
			 WHERE qb.subscription_id = s.id AND `+trafficQuotaSubCond+`
			 ORDER BY (qb.limit_value IS NULL), (qb.limit_value + qb.bonus_value - qb.consumed), qb.period_end DESC NULLS LAST
			 LIMIT 1
		  ) q ON true
		 WHERE sc.token_hash = ?`, append(trafficQuotaSubArgs(now), hash)...).Scan(&row).Error
	if err != nil {
		return PullRow{}, false, mapErr(err)
	}
	if row.CredentialID == uuid.Nil {
		return PullRow{}, false, nil
	}
	return row, true, nil
}

// OpenImport 把凭据的导入窗口开到 until（订阅导入限时）：只对还有效（active）的凭据生效，返回是否改到。
// 窗口已经开得更晚时不往回缩（多次点击取最晚的那次）。
func (r *Repo) OpenImport(ctx context.Context, credID uuid.UUID, until time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE subscription_credentials SET import_open_until = GREATEST(COALESCE(import_open_until, ?), ?)
		  WHERE id = ? AND status = 'active'`,
		until, until, credID,
	)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected > 0, nil
}

// ConsumeImport 用掉一次导入窗口（「导入一次后失效」模式）：窗口还开着（晚于 now）才清空并返回 true；
// 并发的两次拉取只有一次能拿到 true。
func (r *Repo) ConsumeImport(ctx context.Context, credID uuid.UUID, now time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		"UPDATE subscription_credentials SET import_open_until = NULL WHERE id = ? AND import_open_until > ?",
		credID, now,
	)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected > 0, nil
}

// TouchCredential 记一次拉取：fetch_count + 1、last_fetched_at = at。
func (r *Repo) TouchCredential(ctx context.Context, credID uuid.UUID, at time.Time) error {
	err := r.d.Conn(ctx).Exec(
		"UPDATE subscription_credentials SET fetch_count = fetch_count + 1, last_fetched_at = ? WHERE id = ?",
		at, credID,
	).Error
	return mapErr(err)
}

// LinkRow 是用户端链接列表的一行：一份没停用的订阅上的有效凭据，带订阅状态与近期来源数。
type LinkRow struct {
	CredentialID    uuid.UUID  `gorm:"column:credential_id"`
	SubscriptionID  uuid.UUID  `gorm:"column:subscription_id"`
	TokenEncrypted  []byte     `gorm:"column:token_encrypted"`
	FetchCount      int64      `gorm:"column:fetch_count"`
	LastFetchedAt   *time.Time `gorm:"column:last_fetched_at"`
	DistinctSources int        `gorm:"column:distinct_sources"`
	Status          string     `gorm:"column:status"`
	PeriodEnd       time.Time  `gorm:"column:period_end"`
	Permanent       bool       `gorm:"column:permanent"`
	RenewalClosedAt *time.Time `gorm:"column:renewal_closed_at"`
	ImportOpenUntil *time.Time `gorm:"column:import_open_until"`
}

// LinksByUser 读用户每份不是分销的订阅上 status='active' 的凭据，按凭据创建时间倒序：续费窗口没关的，
// 与窗口已关、还绑着有效独立节点授权的（候选；此刻在不在服务由 service 的 grantOnlyServing 按名单口径再筛，第 97 项）。
func (r *Repo) LinksByUser(ctx context.Context, userID uuid.UUID, since, now time.Time) ([]LinkRow, error) {
	var out []LinkRow
	err := r.d.Conn(ctx).Raw(`
		SELECT sc.id AS credential_id,
		       sc.subscription_id,
		       sc.token_encrypted,
		       sc.fetch_count,
		       sc.last_fetched_at,
		       sc.import_open_until,
		       (SELECT count(DISTINCT f.ip_hash)::int
		          FROM subscription_fetch_log f
		         WHERE f.credential_id = sc.id AND f.result = 'ok' AND f.fetched_at > ? AND NOT f.ops) AS distinct_sources,
		       s.status AS status,
		       s.current_period_end AS period_end,
		       s.permanent,
		       s.renewal_closed_at
		  FROM subscription_credentials sc
		  JOIN subscriptions s ON s.id = sc.subscription_id
		 WHERE s.user_id = ?
		   AND NOT s.reseller
		   AND sc.status = 'active'
		   AND (s.renewal_closed_at IS NULL OR EXISTS (SELECT 1 FROM node_grants g WHERE g.subscription_id = s.id
		          AND g.status = 'active' AND (g.expires_at IS NULL OR g.expires_at > ?)))
		 ORDER BY sc.created_at DESC, sc.id DESC`, since, userID, now).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []LinkRow{}, nil
	}
	return out, nil
}

// ActiveCredential 读一份订阅当前的有效凭据（status='active'）；没有返回 false。
func (r *Repo) ActiveCredential(ctx context.Context, subID uuid.UUID) (model.Credential, bool, error) {
	var c model.Credential
	err := r.d.Conn(ctx).Where("subscription_id = ? AND status = 'active'", subID).Take(&c).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.Credential{}, false, nil
		}
		return model.Credential{}, false, mapErr(err)
	}
	return c, true, nil
}

// RevokeActiveCredentials 吊销一份订阅的有效凭据（换链接）；返回被吊销凭据的 id（实时推送用）。
func (r *Repo) RevokeActiveCredentials(ctx context.Context, subID uuid.UUID, reason string, at time.Time, grace *time.Time) ([]uuid.UUID, error) {
	var rows []struct {
		ID uuid.UUID `gorm:"column:id"`
	}
	err := r.d.Conn(ctx).Raw(`
		UPDATE subscription_credentials
		   SET status = 'revoked', revoked_at = ?, revoked_reason = ?,
		       rotated_count = rotated_count + 1, rotated_at = ?, grace_until = ?
		 WHERE subscription_id = ? AND status = 'active'
	RETURNING id`, at, reason, at, grace, subID).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		out[i] = row.ID
	}
	return out, nil
}

// SubscriptionOwner 是一份订阅与它的账号。
type SubscriptionOwner struct {
	ID     uuid.UUID `gorm:"column:id"`
	UserID uuid.UUID `gorm:"column:user_id"`
}

// SubscriptionsByNodeUIDs 按节点用户号（node_uid，或宽限的 grace_node_uid，含已结束的）读订阅与账号，不看状态与资格；按 id 升序、去重。
func (r *Repo) SubscriptionsByNodeUIDs(ctx context.Context, uids []int64) ([]SubscriptionOwner, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	var out []SubscriptionOwner
	err := r.d.Conn(ctx).Raw(`
		SELECT s.id, s.user_id FROM subscriptions s
		 WHERE s.node_uid IN ?
		    OR s.id IN (SELECT g.subscription_id FROM subscription_proxy_graces g WHERE g.grace_node_uid IN ?)
		 ORDER BY s.id`, uids, uids).Scan(&out).Error
	return out, mapErr(err)
}

// ExposedSubscriptions 是可能出现在某批节点名单上的订阅，不看状态、到期与流量：套餐在 planIDs 里的、
// 账号在 adminIDs 里的（管理员进每个池），或在 nodeIDs 上有过独立节点授权的（任何状态；没绑订阅的老授权按账号算）。按 id 升序。
func (r *Repo) ExposedSubscriptions(ctx context.Context, planIDs, adminIDs, nodeIDs []uuid.UUID) ([]SubscriptionOwner, error) {
	var conds []string
	var args []any
	if len(planIDs) > 0 {
		conds, args = append(conds, `s.plan_id IN ?`), append(args, planIDs)
	}
	if len(adminIDs) > 0 {
		conds, args = append(conds, `s.user_id IN ?`), append(args, adminIDs)
	}
	if len(nodeIDs) > 0 {
		conds = append(conds, `EXISTS (SELECT 1 FROM node_grants g WHERE g.node_id IN ?
			AND (g.subscription_id = s.id OR (g.subscription_id IS NULL AND g.user_id = s.user_id)))`)
		args = append(args, nodeIDs)
	}
	if len(conds) == 0 {
		return nil, nil
	}
	var out []SubscriptionOwner
	err := r.d.Conn(ctx).Raw(`SELECT s.id, s.user_id FROM subscriptions s WHERE `+strings.Join(conds, " OR ")+` ORDER BY s.id`, args...).Scan(&out).Error
	return out, mapErr(err)
}

// RotateProxyUUIDs 给这批订阅各换一个新的节点身份（每行各自 gen_random_uuid()），返回实际换了的订阅 id（不存在的跳过）。
// 未结束的宽限一律结束；graceUntil 非空时把换前的 proxy_uuid 记成新的宽限（新取一个 grace_node_uid，excluded 里的服务器不下发）。
// 要在事务里调：先按 id 升序锁行（与 lockOwned 同序，免得和锁同一用户多份订阅的路径反序），之后的语句才看得到
// 并发事务刚提交的宽限行，再结束宽限、记新宽限、换值。
func (r *Repo) RotateProxyUUIDs(ctx context.Context, ids []uuid.UUID, at time.Time, graceUntil *time.Time, excluded []uuid.UUID) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var locked []uuid.UUID
	if err := r.d.Conn(ctx).Raw(`SELECT id FROM subscriptions WHERE id IN ? ORDER BY id FOR NO KEY UPDATE`, ids).Scan(&locked).Error; err != nil {
		return nil, mapErr(err)
	}
	if len(locked) == 0 {
		return nil, nil
	}
	if _, err := r.EndProxyGraces(ctx, locked, at); err != nil {
		return nil, err
	}
	if graceUntil != nil {
		if err := r.d.Conn(ctx).Exec(`
			INSERT INTO subscription_proxy_graces (grace_node_uid, subscription_id, grace_proxy_uuid, rotated_to, excluded_server_ids, expires_at, created_at)
			SELECT nextval(pg_get_serial_sequence('subscriptions', 'node_uid')), id, proxy_uuid, gen_random_uuid(), ?::uuid[], ?, ?
			  FROM subscriptions WHERE id IN ? ORDER BY id`,
			uuidArray(excluded), *graceUntil, at, locked,
		).Error; err != nil {
			return nil, mapErr(err)
		}
	}
	// 刚记了宽限的换成宽限行里定好的新值（名单凭它认宽限还算不算数），其余的随机取
	if err := r.d.Conn(ctx).Exec(`
		UPDATE subscriptions s SET updated_at = now(), proxy_uuid = coalesce(
			(SELECT g.rotated_to FROM subscription_proxy_graces g WHERE g.subscription_id = s.id AND g.ended_at IS NULL), gen_random_uuid())
		 WHERE s.id IN ?`, locked).Error; err != nil {
		return nil, mapErr(err)
	}
	return locked, nil
}

// RotateProxyUUID 给订阅换一个新的节点身份并结束它未结束的宽限，返回新值；订阅不存在返回 uuid.Nil 与 nil 错误。
func (r *Repo) RotateProxyUUID(ctx context.Context, subID uuid.UUID) (uuid.UUID, error) {
	var out struct {
		ProxyUUID uuid.UUID `gorm:"column:proxy_uuid"`
	}
	err := r.d.Conn(ctx).Raw(`
		WITH ended AS (
			UPDATE subscription_proxy_graces SET ended_at = now() WHERE subscription_id = ? AND ended_at IS NULL
		)
		UPDATE subscriptions SET proxy_uuid = gen_random_uuid(), updated_at = now() WHERE id = ? RETURNING proxy_uuid`,
		subID, subID,
	).Scan(&out).Error
	if err != nil {
		return uuid.Nil, mapErr(err)
	}
	return out.ProxyUUID, nil
}

// EndProxyGraces 结束这些订阅未结束的宽限（只写 ended_at，留着行做 grace_node_uid 的归属），返回结束了几条。
func (r *Repo) EndProxyGraces(ctx context.Context, subIDs []uuid.UUID, at time.Time) (int64, error) {
	if len(subIDs) == 0 {
		return 0, nil
	}
	res := r.d.Conn(ctx).Exec(`UPDATE subscription_proxy_graces SET ended_at = ? WHERE subscription_id IN ? AND ended_at IS NULL`, at, subIDs)
	return res.RowsAffected, mapErr(res.Error)
}

// EndDueProxyGraces 结束至多 limit 条已到期的宽限，返回涉及的订阅 id（跳过别的事务正锁着的行，下一轮再收）。
func (r *Repo) EndDueProxyGraces(ctx context.Context, now time.Time, limit int) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.d.Conn(ctx).Raw(`
		UPDATE subscription_proxy_graces SET ended_at = ?
		 WHERE grace_node_uid IN (
			SELECT grace_node_uid FROM subscription_proxy_graces
			 WHERE ended_at IS NULL AND expires_at <= ?
			 ORDER BY expires_at LIMIT ? FOR UPDATE SKIP LOCKED)
		RETURNING subscription_id`, now, now, limit).Scan(&out).Error
	return out, mapErr(err)
}

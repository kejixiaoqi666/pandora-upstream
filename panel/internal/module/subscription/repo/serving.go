package repo

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/model"
)

// ServingRow 是一份订阅侧可服务的订阅（节点名单用）。
type ServingRow struct {
	ID                   uuid.UUID `gorm:"column:id"`
	UserID               uuid.UUID `gorm:"column:user_id"`
	PlanID               uuid.UUID `gorm:"column:plan_id"`
	PlanVersionID        uuid.UUID `gorm:"column:plan_version_id"`
	NodeUID              int64     `gorm:"column:node_uid"`
	ProxyUUID            uuid.UUID `gorm:"column:proxy_uuid"`
	DeviceLimit          *int      `gorm:"column:device_limit"`
	ThrottleKbpsOverride *int      `gorm:"column:throttle_kbps_override"`
	PeriodEnd            time.Time `gorm:"column:period_end"`
	// GraceNodeUID、GraceProxyUUID 是未到期的旧凭据宽限（没有为空）；GraceExcluded 是不下发它的服务器 id，逗号分隔
	GraceNodeUID   *int64     `gorm:"column:grace_node_uid"`
	GraceProxyUUID *uuid.UUID `gorm:"column:grace_proxy_uuid"`
	GraceExcluded  string     `gorm:"column:grace_excluded"`
	// GrantOnly 为真表示这份订阅本身不服务（已过期，或生效中但套餐流量用完），只因绑着能用的独立节点授权才进名单（只放行授权节点）
	GrantOnly bool `gorm:"column:grant_only"`
}

// ServingSubscriptions 一条 SQL 取全部订阅侧可服务的订阅，按 node_uid 升序：
// status = 'active' 且到期时间晚于 now、不是待激活（分销订阅客户第一次拉取才激活，激活时通知名单）；流量没耗尽——本期窗口（trafficQuotaSubCond）里没有任何一行
// remaining <= 0（remaining 是生成列 = limit + bonus − consumed，含本期送的量；不限量行为 NULL 不算）。
// 一个指标可以有多个周期（如 total + day），任一限量行用满都算耗尽，与扣量取「最紧的那行」同一口径；
// 一次性套餐流量用完后订阅仍 active，但不进名单，直到期末。
//
// adminIDs 是管理员的用户 ID：他们的订阅不因流量用尽被移出（管理员不设配额，admin_nodes.go），到期与状态照常判。
// 为空时与没有管理员一样，SQL 里不带这个条件。
//
// 计划：subscriptions 按 status 过滤（生效中的几乎就是全部在用订阅，顺序扫或 subscriptions_active_end_idx），
// 每行的配额走 quota_balances_sub_metric_period_key 前缀探测；宽限左联走 subscription_proxy_graces_open_sub_uidx。
// 宽限只带未结束、没到期、且订阅此后没再换过身份的（proxy_uuid 还是宽限换成的那个；只回滚程序期间旧程序换的也算）。
func (r *Repo) ServingSubscriptions(ctx context.Context, now time.Time, adminIDs []uuid.UUID) ([]ServingRow, error) {
	var out []ServingRow
	served, servedArgs := servedCond(now, adminIDs)
	grantOnly, grantOnlyArgs := grantOnlyCond(now, adminIDs)
	args := append(append([]any{}, servedArgs...), now)
	args = append(append(args, servedArgs...), grantOnlyArgs...)
	err := r.d.Conn(ctx).Raw(`
		SELECT s.id, s.user_id, s.plan_id, s.plan_version_id, s.node_uid, s.proxy_uuid, s.device_limit, s.throttle_kbps_override,
		       s.current_period_end AS period_end,
		       NOT `+served+` AS grant_only,
		       g.grace_node_uid, g.grace_proxy_uuid, coalesce(array_to_string(g.excluded_server_ids, ','), '') AS grace_excluded
		  FROM subscriptions s
		  LEFT JOIN subscription_proxy_graces g ON g.subscription_id = s.id AND g.ended_at IS NULL AND g.expires_at > ? AND g.rotated_to = s.proxy_uuid
		 WHERE NOT s.activation_pending
		   AND (`+served+` OR (`+grantOnly+`))
		 ORDER BY s.node_uid`, args...).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []ServingRow{}, nil
	}
	return out, nil
}

// PoolServedRow 是一份订阅此刻能不能按套餐池服务（Served：名单按池放行的前提，与 ServingSubscriptions 里非 grant_only 的一支
// 同一个条件），以及判池要的属主与套餐版本。
type PoolServedRow struct {
	ID            uuid.UUID `gorm:"column:id"`
	UserID        uuid.UUID `gorm:"column:user_id"`
	PlanVersionID uuid.UUID `gorm:"column:plan_version_id"`
	Served        bool      `gorm:"column:served"`
}

// PoolServed 一条 SQL 读这些订阅的 PoolServedRow（扣量里独立节点授权迟到的流量判套餐池用），不加锁。
func (r *Repo) PoolServed(ctx context.Context, ids []uuid.UUID, now time.Time, adminIDs []uuid.UUID) ([]PoolServedRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []PoolServedRow
	served, args := servedCond(now, adminIDs)
	err := r.d.Conn(ctx).Raw(`SELECT s.id, s.user_id, s.plan_version_id, (NOT s.activation_pending AND `+served+`) AS served
		  FROM subscriptions s WHERE s.id IN ?`, append(args, ids)...).Scan(&out).Error
	return out, mapErr(err)
}

// servedCond 是「订阅本身在服务」（表别名 s）：生效中且流量没耗尽（notExhaustedCond）。
func servedCond(now time.Time, adminIDs []uuid.UUID) (string, []any) {
	cond, args := notExhaustedCond(now, adminIDs)
	return `(s.status = 'active' AND s.current_period_end > ? AND ` + cond + `)`, append([]any{now}, args...)
}

// notExhaustedCond 是「流量没耗尽」的条件（表别名 s）：算数的配额行（trafficQuotaSubCond）里没有一行 remaining <= 0；
// adminIDs 里的用户不看流量（管理员不设配额，admin_nodes.go），为空时不带这一支。
func notExhaustedCond(now time.Time, adminIDs []uuid.UUID) (string, []any) {
	exhausted := `NOT EXISTS (SELECT 1 FROM quota_balances qb
		                    WHERE qb.subscription_id = s.id AND ` + trafficQuotaSubCond + `
		                      AND qb.remaining IS NOT NULL AND qb.remaining <= 0)`
	if len(adminIDs) == 0 {
		return exhausted, trafficQuotaSubArgs(now)
	}
	return `(s.user_id IN ? OR ` + exhausted + `)`, append([]any{adminIDs}, trafficQuotaSubArgs(now)...)
}

// grantServesCond 是「这条有效授权此刻能用」（授权别名 g，订阅别名 s；有效与到期由调用方另判）：
//   - 带限额的（00183）只看自己的流量：本期没用满就能用，与套餐流量无关（用户 2026-12-02 定「给独立节点套餐单独做流量计费」）；
//   - 不限额的（后台手工授权、商品设成不限）流量记在套餐上：套餐流量没耗尽才能用（notExhaustedCond，过期的按冻住的最后一期）。
//
// 名单（grant_only 一支与按节点并入的 ActiveGrantsByNodes）用它。
func grantServesCond(now time.Time, adminIDs []uuid.UUID) (string, []any) {
	cond, args := notExhaustedCond(now, adminIDs)
	return `((g.traffic_limit IS NOT NULL AND g.traffic_used < g.traffic_limit) OR (g.traffic_limit IS NULL AND ` + cond + `))`, args
}

// grantOnlyCond 是「订阅本身不服务、只靠独立节点授权服务」的条件（表别名 s）：名单的 grant_only 一支与拉取的 pullGrantOnly
// 只用它（GrantOnlyServing），名单里有它拉取就能拉，名单里没有拉取就拒；用户端链接列表、换链接、「我的独立节点」也用它。
//   - 订阅本身不服务（servedCond 不成立）：过期或停用（含续费窗口已关：买了独立节点，订阅关窗不影响它，用户 2026-11-21 定、
//     待拍板第 97 项 Puck 代定 B），或生效中但套餐流量用完（只有带限额的授权能让它进来，见下一条）；
//   - 绑着一条有效（未收回、未到期）且能用（grantServesCond）的独立节点授权：带限额的看自己的流量，不限额的按套餐流量
//     （过期的按冻住的最后一期，用户 12-01 定：用完就停）；
//   - 分销订阅不适用（NOT s.reseller）。
//
// 待激活（activation_pending）由调用方另判：待激活的订阅算生效中，走不到这一支。
func grantOnlyCond(now time.Time, adminIDs []uuid.UUID) (string, []any) {
	served, servedArgs := servedCond(now, adminIDs)
	serves, servesArgs := grantServesCond(now, adminIDs)
	args := append(append([]any{}, servedArgs...), now)
	return `NOT s.reseller AND NOT ` + served + `
		AND EXISTS (SELECT 1 FROM node_grants g WHERE g.subscription_id = s.id AND g.status = 'active'
		               AND (g.expires_at IS NULL OR g.expires_at > ?) AND ` + serves + `)`, append(args, servesArgs...)
}

// GrantOnlyServing 是 ids 里此刻只靠独立节点授权服务的订阅（grantOnlyCond，与名单 grant_only 一支同一个条件），一条 SQL。
// 订阅拉取、用户端换链接、「我的独立节点」用。
func (r *Repo) GrantOnlyServing(ctx context.Context, ids []uuid.UUID, now time.Time, adminIDs []uuid.UUID) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return []uuid.UUID{}, nil
	}
	var out []uuid.UUID
	cond, args := grantOnlyCond(now, adminIDs)
	err := r.d.Conn(ctx).Raw(`SELECT s.id FROM subscriptions s WHERE s.id IN ? AND NOT s.activation_pending AND `+cond,
		append([]any{ids}, args...)...).Scan(&out).Error
	return out, mapErr(err)
}

// ClosedLinkUsable 报告续费窗口已关的这份订阅，链接此刻还算不算数：有有效凭据，且没有一条凭据是因为明确终止
// （terminatedReasons：后台终止、分销销毁、注销账号）被吊销的。自然关窗时绑着授权的不吊销链接，算数；终止过的，即使后来又签出
// 有效凭据（d721aa2f 之前后台能给终止过的订阅换链接），也不算。节点购买履约判原来那份能不能用（bindingUsable）用。
func (r *Repo) ClosedLinkUsable(ctx context.Context, subID uuid.UUID, terminatedReasons []string) (bool, error) {
	var out bool
	err := r.d.Conn(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM subscription_credentials WHERE subscription_id = ? AND status = 'active')
		AND NOT EXISTS (SELECT 1 FROM subscription_credentials WHERE subscription_id = ? AND status = 'revoked' AND revoked_reason IN ?)`,
		subID, subID, terminatedReasons).Scan(&out).Error
	return out, mapErr(err)
}

// HasTerminateLeftovers 报告一份订阅还有没有终止要清的东西：有效凭据，或绑在它上面、没收回的独立节点授权（不看到期）。
// 后台终止据此区分「自然关窗、还在服务」与「已终止过」（终止会吊销全部凭据、解绑全部授权）。
func (r *Repo) HasTerminateLeftovers(ctx context.Context, subID uuid.UUID) (bool, error) {
	var out bool
	err := r.d.Conn(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM subscription_credentials WHERE subscription_id = ? AND status = 'active')
		OR EXISTS (SELECT 1 FROM node_grants WHERE subscription_id = ? AND status = 'active')`, subID, subID).Scan(&out).Error
	return out, mapErr(err)
}

// SubscriptionsWithActiveGrants 是 ids 里绑着有效（未收回、未到期）独立节点授权的订阅（关窗扫描据此不吊销它们的凭据）。
func (r *Repo) SubscriptionsWithActiveGrants(ctx context.Context, ids []uuid.UUID, now time.Time) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return []uuid.UUID{}, nil
	}
	var out []uuid.UUID
	err := r.d.Conn(ctx).Raw(`SELECT DISTINCT subscription_id FROM node_grants
		 WHERE subscription_id IN ? AND status = 'active' AND (expires_at IS NULL OR expires_at > ?)`, ids, now).Scan(&out).Error
	return out, mapErr(err)
}

// LockUserSubscriptions 按 id 升序一条语句锁住 userID 名下的这些订阅（FOR NO KEY UPDATE，加锁顺序即输出顺序），
// 返回锁住的行；不属于这个用户的不锁、不返回。节点购买的建单与履约用（service/node_grant_purchase.go）。
func (r *Repo) LockUserSubscriptions(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) ([]model.Subscription, error) {
	if len(ids) == 0 {
		return []model.Subscription{}, nil
	}
	var out []model.Subscription
	err := r.d.Conn(ctx).Raw(`SELECT * FROM subscriptions WHERE user_id = ? AND id IN ? ORDER BY id`+ForNoKeyUpdate.suffix(), userID, ids).Scan(&out).Error
	return out, mapErr(err)
}

// TrafficExhaustion 是一份订阅此刻算数的流量配额行（trafficQuotaSubCond）的用尽情况。
type TrafficExhaustion struct {
	// Any 为真表示有一行用尽（与名单、扣量、拉取同一口径）
	Any bool `gorm:"column:any_row"`
	// UntilEnd 为真表示用尽的行里有一行到订阅期末都不会再滚动（没有期末，或期末不早于订阅的 current_period_end）：
	// 生效中的订阅已在最后一期用完，过期后冻住的也是这一期
	UntilEnd bool `gorm:"column:until_end"`
}

// TrafficExhausted 报告这份订阅此刻算数的流量配额行（trafficQuotaSubCond，与名单、扣量、拉取同一口径）的用尽情况。
// 过期只靠独立节点授权保活的订阅按冻住的最后一期判；不限量的行不算。独立节点续费改绑与报价提示用（service/node_grant_purchase.go）。
func (r *Repo) TrafficExhausted(ctx context.Context, subID uuid.UUID, now time.Time) (TrafficExhaustion, error) {
	var out TrafficExhaustion
	args := append([]any{subID}, trafficQuotaSubArgs(now)...)
	err := r.d.Conn(ctx).Raw(`
		SELECT COALESCE(bool_or(true), false) AS any_row,
		       COALESCE(bool_or(qb.period_end IS NULL OR qb.period_end >= s.current_period_end), false) AS until_end
		  FROM quota_balances qb JOIN subscriptions s ON s.id = qb.subscription_id
		 WHERE qb.subscription_id = ? AND `+trafficQuotaSubCond+`
		   AND qb.remaining IS NOT NULL AND qb.remaining <= 0`, args...).Scan(&out).Error
	return out, mapErr(err)
}

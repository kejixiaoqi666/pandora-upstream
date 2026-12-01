package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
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
	// GrantOnly 为真表示这份订阅本身已过期，只因绑着有效的独立节点授权才进名单（只放行授权节点）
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
// 每行的配额走 quota_balances_sub_metric_period_key 前缀探测；不需要新索引。
func (r *Repo) ServingSubscriptions(ctx context.Context, now time.Time, adminIDs []uuid.UUID) ([]ServingRow, error) {
	var out []ServingRow
	exhausted := `NOT EXISTS (SELECT 1 FROM quota_balances qb
		                    WHERE qb.subscription_id = s.id AND ` + trafficQuotaSubCond + `
		                      AND qb.remaining IS NOT NULL AND qb.remaining <= 0)`
	cond, condArgs := exhausted, trafficQuotaSubArgs(now)
	if len(adminIDs) > 0 {
		cond = `(s.user_id IN ? OR ` + exhausted + `)`
		condArgs = append([]any{adminIDs}, condArgs...)
	}
	// 订阅自己已过期（或已停用）但绑着有效独立节点授权的也进名单（用户 2026-11-21 定：买了独立节点，套餐过期不影响它），
	// 带 grant_only 标记，名单只放行它的授权节点。流量与生效中的同一口径（cond）：过期后配额不再滚动，
	// 按冻住的最后一期判，用完就出名单（用户 12-01 定，trafficQuotaSubCond）。
	// 分销订阅不适用（NOT s.reseller），与订阅拉取同一口径（service/pull.go 的 pullGrantOnly）：链接已经拉不到，名单也不留。
	// 续费窗口已关（renewal_closed_at，含后台终止）的也不留：关窗时凭据被吊销、拉取已拒，名单与拉取对齐（C3 补审，协调 12-01 定）；
	// 关窗扫描提交后通知名单（expire.go 的 closeBatch）
	args := append([]any{now, now}, condArgs...)
	args = append(args, now, now)
	args = append(args, condArgs...)
	err := r.d.Conn(ctx).Raw(`
		SELECT s.id, s.user_id, s.plan_id, s.plan_version_id, s.node_uid, s.proxy_uuid, s.device_limit, s.throttle_kbps_override,
		       s.current_period_end AS period_end,
		       NOT (s.status = 'active' AND s.current_period_end > ?) AS grant_only
		  FROM subscriptions s
		 WHERE NOT s.activation_pending
		   AND ((s.status = 'active' AND s.current_period_end > ? AND `+cond+`)
		        OR (NOT (s.status = 'active' AND s.current_period_end > ?) AND NOT s.reseller AND s.renewal_closed_at IS NULL
		            AND EXISTS (SELECT 1 FROM node_grants g WHERE g.subscription_id = s.id AND g.status = 'active'
		                           AND (g.expires_at IS NULL OR g.expires_at > ?))
		            AND `+cond+`))
		 ORDER BY s.node_uid`, args...).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []ServingRow{}, nil
	}
	return out, nil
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

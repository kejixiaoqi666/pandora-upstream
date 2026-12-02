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
// status = 'active' 且到期时间晚于 now、不是待激活（分销订阅客户第一次拉取才激活，激活时通知名单）；流量没耗尽——本期窗口（trafficQuotaWindowCond）里没有任何一行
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
	wNow, wGrace := trafficQuotaWindow(now)
	exhausted := `NOT EXISTS (SELECT 1 FROM quota_balances qb
		                    WHERE qb.subscription_id = s.id AND ` + trafficQuotaWindowCond + `
		                      AND qb.remaining IS NOT NULL AND qb.remaining <= 0)`
	args := []any{now, wNow, wGrace}
	cond := exhausted
	if len(adminIDs) > 0 {
		cond = `(s.user_id IN ? OR ` + exhausted + `)`
		args = []any{now, adminIDs, wNow, wGrace}
	}
	// 订阅自己已过期（或已停用）但绑着有效独立节点授权的也进名单（用户 2026-11-21 定：买了独立节点，套餐过期不影响它），
	// 带 grant_only 标记，名单只放行它的授权节点；这类行不看流量窗口（过期订阅的配额窗口已不再滚动）
	// 套餐流量用完但独立节点自己的流量还有（00183，用户 2026-12-02 定「只扣节点自己的」）同样只放行授权节点（grant_only）；
	// 不限额的授权（后台送的、旧商品）流量记在套餐上，套餐生效但流量用完时照旧暂停，不进这条。
	served := `(s.status = 'active' AND s.current_period_end > ? AND ` + cond + `)`
	all := append(append([]any{}, args...), args...)
	all = append(all, now, now)
	err := r.d.Conn(ctx).Raw(`
		SELECT s.id, s.user_id, s.plan_id, s.plan_version_id, s.node_uid, s.proxy_uuid, s.device_limit, s.throttle_kbps_override,
		       s.current_period_end AS period_end,
		       NOT `+served+` AS grant_only
		  FROM subscriptions s
		 WHERE NOT s.activation_pending
		   AND (`+served+`
		        OR EXISTS (SELECT 1 FROM node_grants g WHERE g.subscription_id = s.id AND g.status = 'active'
		                      AND (g.expires_at IS NULL OR g.expires_at > ?)
		                      AND ((g.traffic_limit IS NOT NULL AND g.traffic_used < g.traffic_limit)
		                           OR (g.traffic_limit IS NULL AND NOT (s.status = 'active' AND s.current_period_end > ?)))))
		 ORDER BY s.node_uid`, all...).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []ServingRow{}, nil
	}
	return out, nil
}

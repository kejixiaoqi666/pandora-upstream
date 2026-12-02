package repo

// 独立节点授权的流量（00183）：带限额的授权单独计流量，不扣所绑套餐的配额；用完只停这个节点，每月按购买时刻清零。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// grantTrafficLeft 是「这条授权还有流量」：不限额，或本期已用不到限额。名单与线路的有效授权都要带它。
const grantTrafficLeft = `(traffic_limit IS NULL OR traffic_used < traffic_limit)`

// MeteredGrant 是一条带限额、还有余量的有效授权（扣量分流用）。
type MeteredGrant struct {
	ID             uuid.UUID `gorm:"column:id"`
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	NodeID         uuid.UUID `gorm:"column:node_id"`
}

// LockMeteredGrants 取这些订阅上带限额、还有余量、未到期的有效授权并按 id 升序加行锁（并发两批加锁顺序相同）。
func (r *Repo) LockMeteredGrants(ctx context.Context, subIDs []uuid.UUID, now time.Time) ([]MeteredGrant, error) {
	var out []MeteredGrant
	if len(subIDs) == 0 {
		return out, nil
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT id, subscription_id, node_id FROM node_grants
		 WHERE subscription_id IN ? AND status = 'active' AND traffic_limit IS NOT NULL AND traffic_used < traffic_limit
		   AND (expires_at IS NULL OR expires_at > ?)
		 ORDER BY id
		   FOR NO KEY UPDATE`, subIDs, now).Scan(&out).Error
	return out, err
}

// GrantTrafficAdd 是记到一条授权上的流量。
type GrantTrafficAdd struct {
	ID    uuid.UUID
	Bytes int64
}

// AddGrantTraffic 把流量加到授权的本期已用上（调用方已按 id 锁行、只锁了还有余量的），
// 返回因这一批用满限额的授权所绑的订阅 id（可能重复）。
func (r *Repo) AddGrantTraffic(ctx context.Context, adds []GrantTrafficAdd, now time.Time) ([]uuid.UUID, error) {
	if len(adds) == 0 {
		return nil, nil
	}
	vals := make([]string, 0, len(adds))
	args := make([]any, 0, 2*len(adds)+1)
	args = append(args, now)
	for _, a := range adds {
		vals = append(vals, "(?::uuid, ?::bigint)")
		args = append(args, a.ID, a.Bytes)
	}
	var rows []struct {
		SubscriptionID *uuid.UUID
		Full           bool
	}
	err := r.d.Conn(ctx).Raw(fmt.Sprintf(`
		UPDATE node_grants g
		   SET traffic_used = LEAST(g.traffic_used::numeric + v.b, 9223372036854775807)::bigint, updated_at = ?
		  FROM (VALUES %s) AS v(id, b)
		 WHERE g.id = v.id
		RETURNING g.subscription_id, g.traffic_used >= g.traffic_limit AS full`, strings.Join(vals, ",")), args...).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	var full []uuid.UUID
	for _, row := range rows {
		if row.Full && row.SubscriptionID != nil {
			full = append(full, *row.SubscriptionID)
		}
	}
	return full, nil
}

// DueGrantTraffic 是一条到了清零时间的授权。
type DueGrantTraffic struct {
	ID             uuid.UUID  `gorm:"column:id"`
	Anchor         time.Time  `gorm:"column:traffic_anchor"`
	PeriodEnd      time.Time  `gorm:"column:traffic_period_end"`
	Full           bool       `gorm:"column:full"`
	SubscriptionID *uuid.UUID `gorm:"column:subscription_id"`
}

// LockDueGrantTraffic 取本期已结束的有效授权（最多 limit 条）并加锁跳过别人锁着的。
func (r *Repo) LockDueGrantTraffic(ctx context.Context, now time.Time, limit int) ([]DueGrantTraffic, error) {
	var out []DueGrantTraffic
	err := r.d.Conn(ctx).Raw(`
		SELECT id, traffic_anchor, traffic_period_end, traffic_used >= traffic_limit AS full, subscription_id FROM node_grants
		 WHERE status = 'active' AND traffic_period_end IS NOT NULL AND traffic_period_end <= ?
		 ORDER BY traffic_period_end, id
		 LIMIT ?
		   FOR NO KEY UPDATE SKIP LOCKED`, now, limit).Scan(&out).Error
	return out, err
}

// ResetGrantTraffic 把一条授权的本期已用清零并推到新的本期结束。
func (r *Repo) ResetGrantTraffic(ctx context.Context, id uuid.UUID, periodEnd, now time.Time) error {
	return r.d.Conn(ctx).Exec(
		`UPDATE node_grants SET traffic_used = 0, traffic_period_end = ?, updated_at = ? WHERE id = ?`, periodEnd, now, id).Error
}

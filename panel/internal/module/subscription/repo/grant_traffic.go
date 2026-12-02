package repo

// 独立节点授权的流量（00183，用户 2026-12-02 定）：带限额的授权单独计流量，不扣所绑套餐的配额；用完只停这个节点，每月按购买时刻清零。
// 摘自朋友版 a7186e31b，按本仓库的锁序与名单口径改写（见 service/charge.go、serving.go）。

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// grantTrafficLeft 是「这条授权还有流量」（表别名 g）：不限额，或本期已用不到限额。
const grantTrafficLeft = `(g.traffic_limit IS NULL OR g.traffic_used < g.traffic_limit)`

// MeteredGrant 是一条带限额、有效（未收回、未到期）、已绑订阅的授权（扣量分流用）。
type MeteredGrant struct {
	ID             uuid.UUID `gorm:"column:id"`
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	NodeID         uuid.UUID `gorm:"column:node_id"`
}

// LockMeteredGrants 取这些订阅上带限额、本期还有余量的有效授权并按 id 升序加 FOR NO KEY UPDATE（并发两批加锁顺序相同）。
// 已用满的不取（不再往上记）：用满后这个节点上的流量由 MeteredGrantTails 认出，按节点在不在套餐池里分流（service/charge.go）。
func (r *Repo) LockMeteredGrants(ctx context.Context, subIDs []uuid.UUID, now time.Time) ([]MeteredGrant, error) {
	if len(subIDs) == 0 {
		return nil, nil
	}
	var out []MeteredGrant
	err := r.d.Conn(ctx).Raw(`
		SELECT id, subscription_id, node_id FROM node_grants
		 WHERE subscription_id IN ? AND status = 'active' AND traffic_limit IS NOT NULL AND traffic_used < traffic_limit
		   AND (expires_at IS NULL OR expires_at > ?)
		 ORDER BY id
		   FOR NO KEY UPDATE`, subIDs, now).Scan(&out).Error
	return out, mapErr(err)
}

// MeteredGrantTails 是这些订阅上带限额的授权里，迟到的上报还可能落到的那些：没收回且没到期或到期不到 since 的（含已用满的、
// 到期还没翻状态的），收回或到期在 since 之后的（结束时刻取收回、到期、最后修改里最早的）。同一（订阅, 节点）上还有一条没收回、
// 没到期的不限额授权时不算（那条的流量照旧记套餐）。不加锁：只用来分流，不写这些行；调用方先用 LockMeteredGrants 锁住还有余量的，
// 两次读之间别人改了的，落在哪边都不多扣（service/charge.go）。
// 计划：没收回的一支走 node_grants_subscription_idx（部分索引，只含 active），收回或到期翻了状态的一支按本份上报的节点走
// node_grants_node_idx（每个节点历来的授权条数），都不扫全表；这条每份流量上报都跑。
func (r *Repo) MeteredGrantTails(ctx context.Context, subIDs, nodeIDs []uuid.UUID, now, since time.Time) ([]MeteredGrant, error) {
	if len(subIDs) == 0 || len(nodeIDs) == 0 {
		return nil, nil
	}
	var out []MeteredGrant
	err := r.d.Conn(ctx).Raw(`
		SELECT g.id, g.subscription_id, g.node_id
		  FROM (SELECT id, subscription_id, node_id FROM node_grants
		         WHERE subscription_id IN ? AND status = 'active' AND traffic_limit IS NOT NULL
		           AND (expires_at IS NULL OR expires_at > ?)
		        UNION ALL
		        SELECT id, subscription_id, node_id FROM node_grants
		         WHERE node_id IN ? AND status <> 'active' AND subscription_id IN ? AND traffic_limit IS NOT NULL
		           AND LEAST(revoked_at, expires_at, updated_at) > ?) g
		 WHERE NOT EXISTS (SELECT 1 FROM node_grants f
		                    WHERE f.subscription_id = g.subscription_id AND f.node_id = g.node_id AND f.status = 'active'
		                      AND f.traffic_limit IS NULL AND (f.expires_at IS NULL OR f.expires_at > ?))
		 ORDER BY g.id`, subIDs, since, nodeIDs, subIDs, since, now).Scan(&out).Error
	return out, mapErr(err)
}

// GrantTrafficAdd 是记到一条授权上的流量。
type GrantTrafficAdd struct {
	ID    uuid.UUID `json:"id"`
	Bytes int64     `json:"bytes"`
}

// AddGrantTraffic 把流量饱和加到授权的本期已用上（调用方已按 id 锁行），返回因这一批刚用满限额的授权所绑的订阅 id（可能重复）。
func (r *Repo) AddGrantTraffic(ctx context.Context, adds []GrantTrafficAdd, now time.Time) ([]uuid.UUID, error) {
	if len(adds) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(adds)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		SubscriptionID *uuid.UUID `gorm:"column:subscription_id"`
		Newly          bool       `gorm:"column:newly"`
	}
	err = r.d.Conn(ctx).Raw(`
		UPDATE node_grants g
		   SET traffic_used = CASE WHEN g.traffic_used > 9223372036854775807 - c.bytes
		                           THEN 9223372036854775807 ELSE g.traffic_used + c.bytes END,
		       updated_at = ?
		  FROM jsonb_to_recordset(?::jsonb) AS c(id uuid, bytes bigint)
		 WHERE g.id = c.id
		RETURNING g.subscription_id, (old.traffic_used < old.traffic_limit AND new.traffic_used >= new.traffic_limit) AS newly`,
		now, string(b)).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if len(rows) != len(adds) {
		return nil, fmt.Errorf("subscription: 写回授权流量改到 %d 行，应为 %d 行", len(rows), len(adds))
	}
	var full []uuid.UUID
	for _, row := range rows {
		if row.Newly && row.SubscriptionID != nil {
			full = append(full, *row.SubscriptionID)
		}
	}
	return full, nil
}

// DueGrantTraffic 是一条到了清零时间的授权。
type DueGrantTraffic struct {
	ID             uuid.UUID  `gorm:"column:id"`
	Anchor         time.Time  `gorm:"column:traffic_anchor"`
	Full           bool       `gorm:"column:full"`
	SubscriptionID *uuid.UUID `gorm:"column:subscription_id"`
}

// LockDueGrantTraffic 取本期已结束的有效授权（最多 limit 条，走 node_grants_traffic_due_idx）并加锁，跳过别人锁着的
// （正被扣量锁着的这一轮跳过，下一分钟再清）。
func (r *Repo) LockDueGrantTraffic(ctx context.Context, now time.Time, limit int) ([]DueGrantTraffic, error) {
	var out []DueGrantTraffic
	err := r.d.Conn(ctx).Raw(`
		SELECT id, traffic_anchor, traffic_used >= traffic_limit AS full, subscription_id FROM node_grants
		 WHERE status = 'active' AND traffic_period_end IS NOT NULL AND traffic_period_end <= ?
		 ORDER BY traffic_period_end, id
		 LIMIT ?
		   FOR NO KEY UPDATE SKIP LOCKED`, now, limit).Scan(&out).Error
	return out, mapErr(err)
}

// ResetGrantTraffic 把一条授权的本期已用清零并推到新的本期结束。
func (r *Repo) ResetGrantTraffic(ctx context.Context, id uuid.UUID, periodEnd, now time.Time) error {
	return mapErr(r.d.Conn(ctx).Exec(
		`UPDATE node_grants SET traffic_used = 0, traffic_period_end = ?, updated_at = ? WHERE id = ?`, periodEnd, now, id).Error)
}

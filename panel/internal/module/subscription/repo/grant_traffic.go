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
// 已用满的不取：节点同时在套餐的池里时，用满后仍能经套餐连上，这部分要记回套餐，不能因为挂着授权就白用
// （越过限额的那一批整笔记在授权上，名单摘掉前迟到的少量上报记在套餐上）。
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

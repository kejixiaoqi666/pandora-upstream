package repo

// 给 security 的节点防御批量读（2026-11-12 批 4.5b 防御表迁走后，原来连 servers / nodes / node_pools 的那几段改由这里给事实）。
// 每个方法一条 SQL。

import (
	"context"

	"github.com/google/uuid"
)

type idName struct {
	ID   uuid.UUID
	Name string
}

func (r *Repo) idNames(ctx context.Context, q string, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []idName
	if err := r.d.Conn(ctx).Raw(q, ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row.Name
	}
	return out, nil
}

// DefenseServerNames 是这些服务器里在役的那些的名字：草稿、已退役（含已删除，库里只有这两种能删）的不出现。
// 防御状态行按服务器留着，没在服务的机器还在上报时不进总览、规则同步与告警（2026-11-29 修「要看」误报）。
func (r *Repo) DefenseServerNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return r.idNames(ctx, `SELECT id, name FROM servers WHERE id IN ? AND status NOT IN ('draft', 'retired') AND deleted_at IS NULL`, ids)
}

// DefenseNodeNames 是这些节点的名称（nodes.name，不是展示名），含已删除的。
func (r *Repo) DefenseNodeNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return r.idNames(ctx, `SELECT id, name FROM nodes WHERE id IN ?`, ids)
}

// PoolFactRow 是一个权限组的名字与状态。
type PoolFactRow struct {
	ID     uuid.UUID
	Name   string
	Status string
}

// PoolFacts 是这些权限组的名字与状态；不存在的不出现。
func (r *Repo) PoolFacts(ctx context.Context, ids []uuid.UUID) ([]PoolFactRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []PoolFactRow
	err := r.d.Conn(ctx).Raw(`SELECT id, name, status FROM node_pools WHERE id IN ?`, ids).Scan(&rows).Error
	return rows, err
}

// ServerPoolRow 是一台未删除的服务器与它未删除节点所在的一个权限组；服务器上没有挂池的节点时 PoolID 为 nil（仍出一行）。
type ServerPoolRow struct {
	ServerID uuid.UUID
	PoolID   *uuid.UUID
}

// ServerPools 读这些服务器里未删除的那些，连同它们未删除节点所在的权限组（去重）。
func (r *Repo) ServerPools(ctx context.Context, ids []uuid.UUID) ([]ServerPoolRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []ServerPoolRow
	err := r.d.Conn(ctx).Raw(`
		SELECT s.id AS server_id, p.pool_id
		  FROM servers s
		  LEFT JOIN (SELECT DISTINCT n.server_id, m.pool_id
		               FROM nodes n JOIN node_pool_members m ON m.node_id = n.id
		              WHERE n.deleted_at IS NULL AND n.server_id IN ?) p ON p.server_id = s.id
		 WHERE s.id IN ? AND s.deleted_at IS NULL`, ids, ids).Scan(&rows).Error
	return rows, err
}

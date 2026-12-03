package service

// 防御表只存 id；服务器名、节点名、权限组名与状态经 node 的端口批量补（迁入前是在 SQL 里连 node 的表）。
// 排序与迁入前的 ORDER BY 同口径：库的排序规则是 C.UTF-8，按码点比，与 Go 的字符串比较一致。

import (
	"bytes"
	"context"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
)

// withServerNames 补服务器名并按 (名字, id) 排序；不在役（草稿、已退役、已删除）或服务器表里没有的行去掉。
func (s *Service) withServerNames(ctx context.Context, rows []repo.DefenseServerRow) ([]repo.DefenseServerRow, error) {
	if len(rows) == 0 {
		return rows, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ServerID)
	}
	names, err := s.nodes.DefenseServerNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]repo.DefenseServerRow, 0, len(rows))
	for _, r := range rows {
		name, ok := names[r.ServerID]
		if !ok {
			continue
		}
		r.ServerName = name
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ServerName != out[j].ServerName {
			return out[i].ServerName < out[j].ServerName
		}
		return bytes.Compare(out[i].ServerID[:], out[j].ServerID[:]) < 0
	})
	return out, nil
}

// withNodeNames 给按入站的合计补节点名；入站标签不是规范写法的节点 id、或节点表里没有时名字为空（与迁入前按 id::text 左连接同效）。
func (s *Service) withNodeNames(ctx context.Context, rows []repo.DefenseInboundRow) error {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		if id, err := uuid.Parse(r.Inbound); err == nil && id.String() == r.Inbound {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	names, err := s.nodes.DefenseNodeNames(ctx, ids)
	if err != nil {
		return err
	}
	for i := range rows {
		if id, err := uuid.Parse(rows[i].Inbound); err == nil && id.String() == rows[i].Inbound {
			rows[i].NodeName = names[id]
		}
	}
	return nil
}

// groupRow 是一条权限组覆盖连同池的事实。
type groupRow struct {
	repo.DefenseGroupSettingsRow
	pool DefensePool
}

// withPools 给权限组覆盖补池名与状态，按 (小写池名, 池 id) 排序；池不存在的去掉（外键级联，正常不会出现）。
func (s *Service) withPools(ctx context.Context, rows []repo.DefenseGroupSettingsRow) ([]groupRow, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.PoolID)
	}
	pools, err := s.nodes.DefensePools(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]groupRow, 0, len(rows))
	for _, r := range rows {
		p, ok := pools[r.PoolID]
		if !ok {
			continue
		}
		out = append(out, groupRow{DefenseGroupSettingsRow: r, pool: p})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].pool.Name), strings.ToLower(out[j].pool.Name)
		if a != b {
			return a < b
		}
		return bytes.Compare(out[i].PoolID[:], out[j].PoolID[:]) < 0
	})
	return out, nil
}

// effectiveDefense 算这些服务器的有效开关：服务器与池的对应由 node 给，开关由本模块的表算。
func (s *Service) effectiveDefense(ctx context.Context, serverIDs []uuid.UUID) (map[uuid.UUID]repo.DefenseEffRow, error) {
	if len(serverIDs) == 0 {
		return map[uuid.UUID]repo.DefenseEffRow{}, nil
	}
	servers, pairs, err := s.nodes.DefenseServerPools(ctx, serverIDs)
	if err != nil {
		return nil, err
	}
	pp := make([]repo.ServerPool, len(pairs))
	for i, p := range pairs {
		pp[i] = repo.ServerPool{ServerID: p.ServerID, PoolID: p.PoolID}
	}
	return s.repo.EffectiveDefense(ctx, servers, pp)
}

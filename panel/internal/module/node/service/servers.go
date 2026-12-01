package service

// 服务器的后台编排（列表、详情、建、改、改状态、删）与给节点写用的服务器锁。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// serverNameTaken 是服务器重名的 409。
func serverNameTaken() error {
	return &errs.Error{Code: errs.Conflict, Message: "服务器名称已存在", Fields: map[string]string{"name": "服务器名称已存在"}}
}

// serverWriteErr 把 repo 写服务器的错误译成对外错误。
func serverWriteErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, repo.ErrServerNameTaken):
		return serverNameTaken()
	case errors.Is(err, repo.ErrInventoryCheck):
		return inventoryConflict("服务器数据不满足约束，这次修改没有生效")
	}
	return err
}

// serverAudit 写一条服务器审计。
func (s *Service) serverAudit(ctx context.Context, action string, id uuid.UUID, data map[string]any) error {
	return s.audit.Write(ctx, auditsvc.Event{Action: action, ResourceType: "server", ResourceID: &id, Data: data})
}

// serverMetricsByID 批量取服务器最新一个指标点（一条 SQL）。
func (s *Service) serverMetricsByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]repo.MetricRow, error) {
	out := make(map[uuid.UUID]repo.MetricRow, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.repo.LatestMetrics(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ServerID] = r
	}
	return out, nil
}

// applyServerMetrics 把最新指标点填进 Server：MB、GB 按 1024 进制整除（与 buildNodeMetrics 一致）。
func applyServerMetrics(out *Server, m repo.MetricRow) {
	cpu := int(m.CPUBp)
	memU := m.MemUsedBytes >> 20
	memT := m.MemTotalBytes >> 20
	diskU := m.DiskUsedBytes >> 30
	diskT := m.DiskTotalBytes >> 30
	at := m.RecordedAt
	out.CPUBp = &cpu
	out.MemUsedMB = &memU
	out.MemTotalMB = &memT
	out.DiskUsedGB = &diskU
	out.DiskTotalGB = &diskT
	out.MetricsAt = &at
}

// ListServers 列出未删除的服务器（最多 500 台），带名下节点计数。
func (s *Service) ListServers(ctx context.Context, f ServerFilter) ([]Server, error) {
	if err := serverValidateQuery(&f); err != nil {
		return nil, err
	}
	rows, err := s.repo.ListServers(ctx, f.Status, f.Query)
	if err != nil {
		return nil, err
	}
	out := make([]Server, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	counts, err := s.repo.ServerNodeCounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	metrics, err := s.serverMetricsByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	opts, jobs, err := s.ServerUpgradeViews(ctx, rows)
	if err != nil {
		return nil, err
	}
	seqs, err := s.repo.ActiveIdentitySeqs(ctx, ids, s.identityNow())
	if err != nil {
		return nil, err
	}
	now := s.now()
	for _, r := range rows {
		srv := serverFromModel(r, counts[r.ID], now)
		_, srv.Enrolled = seqs[r.ID]
		srv.Transport = s.sessionTransport(r.ID)
		srv.ConfiguredTransports = s.configuredTransports(r.ID)
		if m, ok := metrics[r.ID]; ok {
			applyServerMetrics(&srv, m)
		}
		applyServerUpgrade(&srv, opts, jobs)
		out = append(out, srv)
	}
	return out, nil
}

// applyServerUpgrade 把 ServerUpgradeViews 的结果填进 Server。
func applyServerUpgrade(srv *Server, opts map[uuid.UUID]fleetsvc.ServerUpgradeOption, jobs map[uuid.UUID]fleetsvc.ServerUpgradeJob) {
	srv.Upgrade = opts[srv.ID]
	if j, ok := jobs[srv.ID]; ok {
		srv.LastUpgrade = &j
	}
}

// GetServer 读一台未删除的服务器；没有回 404。
func (s *Service) GetServer(ctx context.Context, id uuid.UUID) (Server, error) {
	m, found, err := s.repo.ServerByID(ctx, id, false)
	if err != nil {
		return Server{}, err
	}
	if !found {
		return Server{}, errs.New(errs.NotFound)
	}
	counts, err := s.repo.ServerNodeCounts(ctx, []uuid.UUID{id})
	if err != nil {
		return Server{}, err
	}
	srv := serverFromModel(m, counts[id], s.now())
	srv.Transport = s.sessionTransport(id)
	srv.ConfiguredTransports = s.configuredTransports(id)
	if srv.Enrolled, err = s.repo.HasActiveIdentity(ctx, id, s.identityNow()); err != nil {
		return Server{}, err
	}
	metrics, err := s.serverMetricsByID(ctx, []uuid.UUID{id})
	if err != nil {
		return Server{}, err
	}
	if mt, ok := metrics[id]; ok {
		applyServerMetrics(&srv, mt)
	}
	opts, jobs, err := s.ServerUpgradeViews(ctx, []model.Server{m})
	if err != nil {
		return Server{}, err
	}
	applyServerUpgrade(&srv, opts, jobs)
	return srv, nil
}

// CreateServer 新建一台草稿服务器。
func (s *Service) CreateServer(ctx context.Context, in ServerInput) (Server, error) {
	if err := serverValidateInput(&in); err != nil {
		return Server{}, err
	}
	fields := map[string]string{}
	region, _ := serverRegionResolve(fields, &in.Region, in.RegionCode, in.City, serverRegion{})
	if len(fields) > 0 {
		return Server{}, errs.Invalid(fields)
	}
	m := model.Server{
		Name:          in.Name,
		RegionCode:    region.Code,
		City:          region.City,
		Hostname:      serverOptText(in.Hostname),
		DDNSHost:      serverOptText(in.DDNSHost),
		PublicIPv4:    serverOptText(in.PublicIPv4),
		PublicIPv6:    serverOptText(in.PublicIPv6),
		PrivateIPv4:   serverOptText(in.PrivateIPv4),
		Architecture:  serverOptText(in.Architecture),
		OSName:        serverOptText(in.OSName),
		CapacityNodes: in.CapacityNodes,
		Notes:         serverOptText(in.Notes),
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.InsertServer(ctx, &m); err != nil {
			return serverWriteErr(err)
		}
		s.serverChanged(ctx, realtime.OpInsert, m.ID)
		return s.serverAudit(ctx, "server.create", m.ID, map[string]any{"name": m.Name, "status": ServerDraft})
	})
	if err != nil {
		return Server{}, err
	}
	return s.GetServer(ctx, m.ID)
}

// serverLockForWrite 锁住服务器行并核对版本：不存在回 404，版本不等回 409。
func (s *Service) serverLockForWrite(ctx context.Context, id uuid.UUID, rowVersion int64) (model.Server, error) {
	m, found, err := s.repo.ServerByID(ctx, id, true)
	if err != nil {
		return model.Server{}, err
	}
	if !found {
		return model.Server{}, errs.New(errs.NotFound)
	}
	if m.RowVersion != rowVersion {
		return model.Server{}, serverVersionConflict(m.RowVersion)
	}
	return m, nil
}

// PatchServer 改服务器的资料（不改状态）；给了的字段才改，文本给空串即清空。
func (s *Service) PatchServer(ctx context.Context, id uuid.UUID, in ServerPatch) (Server, error) {
	if err := serverValidatePatch(&in); err != nil {
		return Server{}, err
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.serverLockForWrite(ctx, id, in.RowVersion)
		if err != nil {
			return err
		}
		if in.CapacityNodes != nil {
			used, err := s.repo.CountLiveNodesOnServer(ctx, id)
			if err != nil {
				return err
			}
			if *in.CapacityNodes < used {
				return &errs.Error{Code: errs.Conflict, Message: "服务器容量不能低于当前节点占用",
					Fields: map[string]string{"capacity_nodes": fmt.Sprintf("minimum=%d", used)}}
			}
			m.CapacityNodes = *in.CapacityNodes
		}
		if in.Name != nil {
			m.Name = *in.Name
		}
		// 地区要按原值合并（只给了城市时沿用原来的代码），所以在锁住行之后算
		fields := map[string]string{}
		region, _ := serverRegionResolve(fields, in.Region, in.RegionCode, in.City, serverRegion{Code: m.RegionCode, City: m.City})
		if len(fields) > 0 {
			return errs.Invalid(fields)
		}
		m.RegionCode, m.City = region.Code, region.City
		for _, f := range []struct {
			in  *string
			dst **string
		}{
			{in.Hostname, &m.Hostname},
			{in.DDNSHost, &m.DDNSHost},
			{in.PublicIPv4, &m.PublicIPv4},
			{in.PublicIPv6, &m.PublicIPv6},
			{in.PrivateIPv4, &m.PrivateIPv4},
			{in.Architecture, &m.Architecture},
			{in.OSName, &m.OSName},
			{in.Notes, &m.Notes},
		} {
			if f.in != nil {
				*f.dst = serverOptText(*f.in)
			}
		}
		ok, err := s.repo.UpdateServerProfile(ctx, id, in.RowVersion, &m)
		if err != nil {
			return serverWriteErr(err)
		}
		if !ok {
			return serverVersionConflict(m.RowVersion)
		}
		s.serverChanged(ctx, realtime.OpUpdate, id)
		return s.serverAudit(ctx, "server.update", id, map[string]any{"before_row_version": in.RowVersion, "name": m.Name})
	})
	if err != nil {
		return Server{}, err
	}
	return s.GetServer(ctx, id)
}

// SetServerStatus 改服务器状态：按转换表；进 ready 要求名下有在役节点。改动影响下发，推进两个纪元。
// 退役时在同一事务里吊销身份、作废未用令牌，提交后让会话层发 Tombstone 断流。
func (s *Service) SetServerStatus(ctx context.Context, id uuid.UUID, rowVersion int64, status, reason string) (Server, error) {
	status = strings.TrimSpace(status)
	reason = strings.TrimSpace(reason)
	fields := map[string]string{}
	if rowVersion <= 0 {
		fields["row_version"] = serverRowVersionNeeded
	}
	if !ValidServerStatus(status) {
		fields["status"] = "不支持的服务器状态"
	}
	if strings.ContainsRune(reason, 0) {
		fields["reason"] = serverNulMessage
	} else if utf8.RuneCountInString(reason) > serverReasonMax {
		fields["reason"] = fmt.Sprintf("内容过长，最多允许 %d 个字符", serverReasonMax)
	}
	if len(fields) > 0 {
		return Server{}, errs.Invalid(fields)
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.serverLockForWrite(ctx, id, rowVersion)
		if err != nil {
			return err
		}
		if !CanServerTransition(m.Status, status) {
			return &errs.Error{Code: errs.Conflict, Message: "不允许的服务器状态转换",
				Fields: map[string]string{"status": m.Status + " -> " + status}}
		}
		if status == ServerReady {
			has, err := s.repo.ServerHasActiveNode(ctx, id)
			if err != nil {
				return err
			}
			if !has {
				return &errs.Error{Code: errs.Conflict, Message: serverNoActiveNodeMsg,
					Fields: map[string]string{"nodes": "requires_valid_active_node"}}
			}
		}
		ok, err := s.repo.SetServerStatus(ctx, id, m.Status, rowVersion, status, serverOptText(reason))
		if err != nil {
			return serverWriteErr(err)
		}
		if !ok {
			return serverVersionConflict(m.RowVersion)
		}
		s.serverChanged(ctx, realtime.OpUpdate, id)
		var revoked []uuid.UUID
		var voided int64
		if status == ServerRetired {
			revoked, voided, err = s.revokeServerIdentities(ctx, id, identityRevokeReasonRetired, TombstoneServerRetired)
			if err != nil {
				return err
			}
		}
		auditData := map[string]any{"from": m.Status, "to": status, "reason": reason}
		if status == ServerRetired {
			auditData["revoked_identity_ids"] = identityIDStrings(revoked)
			auditData["voided_tokens"] = voided
		}
		if err := s.serverAudit(ctx, "server.status_change", id, auditData); err != nil {
			return err
		}
		s.MarkUsersChanged(ctx)
		s.MarkConfigChanged(ctx)
		return nil
	})
	if err != nil {
		return Server{}, err
	}
	return s.GetServer(ctx, id)
}

// DeleteServer 一键删除服务器（用户 2026-11-28 定，照 Xboard：不用先退役、不用先挪走节点）：
// 名下在役节点退役（从订阅与名单消失），草稿与已停用的解绑留作配置，落地在这台上的链式成员撤掉链路；
// 服务器记为 retired 并软删。同一事务里吊销身份、作废未用令牌，提交后让会话层发 Tombstone 断流。历史流量与账本不动。
//
// 遇 40P01 / 40001 整笔重试，最多 serverDeleteAttempts 次，还不行回 409（C2f 第三轮审查应改 3）：锁序服务器 → 节点同心跳，
// 与改节点端口、绑定、换机（节点 → 服务器）反序，同时操作同一台时可能死锁；整笔已回滚，重来是安全的。
// 在已有事务里调时只试一次、把原始错误交给外层（第四轮审查建议）：那时出错的是外层事务，它已中止，重试只会拿到 25P02。
func (s *Service) DeleteServer(ctx context.Context, id uuid.UUID, rowVersion int64) error {
	if rowVersion <= 0 {
		return inventoryInvalid("row_version", serverRowVersionNeeded)
	}
	if tx.InTx(ctx) {
		return s.tx.Do(ctx, func(ctx context.Context) error { return s.deleteServerTx(ctx, id, rowVersion) })
	}
	for attempt := 1; ; attempt++ {
		err := s.tx.Do(ctx, func(ctx context.Context) error { return s.deleteServerTx(ctx, id, rowVersion) })
		if err == nil || !repo.IsRetryable(err) || ctx.Err() != nil {
			return err
		}
		if attempt >= serverDeleteAttempts {
			return inventoryConflict(serverDeleteBusyMsg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt*attempt) * 5 * time.Millisecond):
		}
	}
}

// serverDeleteAttempts 是删服务器遇到死锁或序列化失败时的总尝试次数。
const serverDeleteAttempts = 3

// serverDeleteBusyMsg 是删服务器重试用完仍死锁时回的 409 文案。
const serverDeleteBusyMsg = "服务器或名下节点正在被修改，请稍后再试"

func (s *Service) deleteServerTx(ctx context.Context, id uuid.UUID, rowVersion int64) error {
	// 锁序服务器 → 节点，同心跳（RecordBeat 一条语句先改 servers 再改 nodes；反过来 40P01，C2f 第二轮审查应改 4）。
	// 锁住服务器后绑定、改绑（要服务器行锁）进不来，名下节点不会再多；再按 id 锁住它们，核对、收尾、退役都在这把锁下，
	// 期间上架商品（LockSaleNode 的 FOR UPDATE）等到提交后读到节点已退役（C2f 审查应改 2）
	m, err := s.serverLockForWrite(ctx, id, rowVersion)
	if err != nil {
		return err
	}
	if err := s.repo.LockServerLiveNodes(ctx, id); err != nil {
		return err
	}
	// 软删把服务器记为 retired、名下在役节点退役（repo 的 SQL 里写死了这两种转换），先过转换表；
	// 在役（ready）没有直达 retired 的边，删除按「先排空再退役」两步走，两条边都得在表里
	viaDraining := CanServerTransition(m.Status, ServerDraining) && CanServerTransition(ServerDraining, ServerRetired)
	if m.Status != ServerRetired && !CanServerTransition(m.Status, ServerRetired) && !viaDraining {
		return errs.Wrap(errs.Internal, fmt.Errorf("服务器状态机不允许 %s -> %s", m.Status, ServerRetired))
	}
	if !CanNodeTransition(NodeActive, NodeRetired) {
		return errs.Wrap(errs.Internal, fmt.Errorf("节点状态机不允许 %s -> %s", NodeActive, NodeRetired))
	}
	live, err := s.refuseSoldNodes(ctx, id)
	if err != nil {
		return err
	}
	// 会退役的节点（退役是终态，同删节点）在同一事务里收尾：还卖着的上面已经挡住了，剩下的只有后台送的授权
	// （或付费段已用完的），照删节点的口径只作废、不退款（第 32 项），退款合计必然是 0。收尾时重算的结果再按同一个
	// sold 判一次：预检不加锁，期间有人买了、商品又上架了，就整笔回滚、同样回 409。只解绑的草稿与已停用节点留作配置，授权不动。
	if s.sales != nil {
		for _, r := range live {
			if r.ServingStatus != NodeActive {
				continue
			}
			impact, err := s.sales.WindDownNodeSales(ctx, r.ID, r.Name, decimal.Zero)
			if err != nil {
				return err
			}
			if impact.sold() {
				return soldNodesError([]string{r.Name})
			}
		}
	}
	if err := s.releaseChainLinksOfServer(ctx, id); err != nil {
		return err
	}
	silenced, unbound, nodeIDs, err := s.repo.DetachServerNodes(ctx, id)
	if err != nil {
		return serverWriteErr(err)
	}
	ok, err := s.repo.SoftDeleteServer(ctx, id, rowVersion)
	if err != nil {
		return serverWriteErr(err)
	}
	if !ok {
		return serverVersionConflict(m.RowVersion)
	}
	s.serverChanged(ctx, realtime.OpDelete, id)
	s.nodesChanged(ctx, nodeIDs)
	revoked, voided, err := s.revokeServerIdentities(ctx, id, identityRevokeReasonDeleted, TombstoneServerDeleted)
	if err != nil {
		return err
	}
	if err := s.serverAudit(ctx, "server.delete", id, map[string]any{
		"status": m.Status, "silenced_nodes": silenced, "unbound_nodes": unbound,
		"revoked_identity_ids": identityIDStrings(revoked),
		"voided_tokens":        voided,
	}); err != nil {
		return err
	}
	s.MarkUsersChanged(ctx)
	s.MarkConfigChanged(ctx)
	return nil
}

// lockServerForNodes 锁服务器行（FOR UPDATE）并检查能不能再放一个节点：不存在 422、已退役 409、容量满 409。
func (s *Service) lockServerForNodes(ctx context.Context, id uuid.UUID) (model.Server, error) {
	m, found, err := s.repo.ServerByID(ctx, id, true)
	if err != nil {
		return model.Server{}, err
	}
	if !found {
		return model.Server{}, inventoryInvalid("server_id", "服务器不存在或已删除")
	}
	if m.Status == ServerRetired {
		return model.Server{}, inventoryConflict("目标服务器已退役，不接受节点")
	}
	used, err := s.repo.CountLiveNodesOnServer(ctx, id)
	if err != nil {
		return model.Server{}, err
	}
	if used >= m.CapacityNodes {
		return model.Server{}, &errs.Error{Code: errs.Conflict, Message: "目标服务器容量已满",
			Fields: map[string]string{"capacity_nodes": fmt.Sprintf("%d/%d", used, m.CapacityNodes)}}
	}
	return m, nil
}

// lockServerRow 只锁服务器行（改端口时用，不查容量）；服务器已删除返回 found=false。
func (s *Service) lockServerRow(ctx context.Context, id uuid.UUID) (model.Server, bool, error) {
	return s.repo.ServerByID(ctx, id, true)
}

// serverSoldNodesMsg 是删服务器时名下还有单独在卖的节点（PR #79 审查应改 3）。
const serverSoldNodesMsg = "这台服务器上有节点还在单独卖，或有人付费买的时长还没用完（升级前买的分不清用没用完，也按没用完算），先到「节点」页逐个删除这些节点（会下架商品、按剩余天数退款），再删服务器"

// refuseSoldNodes 在删服务器的事务里挡住名下还在单独卖的节点（口径同预检的 Sold），fields.nodes 列出节点名；
// 没挡住时返回名下没删、没退役的节点。
func (s *Service) refuseSoldNodes(ctx context.Context, serverID uuid.UUID) ([]repo.ServerNodeRow, error) {
	rows, err := s.repo.ServerLiveNodes(ctx, serverID)
	if err != nil {
		return nil, err
	}
	sold, err := s.soldNodes(ctx, rows)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range rows {
		if sold[r.ID] {
			names = append(names, r.Name)
		}
	}
	if len(names) == 0 {
		return rows, nil
	}
	return nil, soldNodesError(names)
}

func soldNodesError(names []string) error {
	return &errs.Error{Code: errs.Conflict, Message: serverSoldNodesMsg,
		Fields: map[string]string{"reason": "nodes_sold", "nodes": strings.Join(names, "、")}}
}

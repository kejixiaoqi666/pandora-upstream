package service

// 服务器换机：新旧实例并行接入后，原子切换节点对外地址。这里只表示“已切换”，真实客户端验收仍由运维完成。

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

const cutoverReasonMax = 500

// ServerCutoverNode 是一次换机中的一条节点地址变更；旧值与版本同时作为并发前提。
type ServerCutoverNode struct {
	ID         uuid.UUID
	RowVersion int64
	FromHost   string
	ToHost     string
}

// ServerCutoverInput 是服务器换机事务输入。
type ServerCutoverInput struct {
	RowVersion       int64
	TargetInstanceID uuid.UUID
	Reason           string
	Nodes            []ServerCutoverNode
	// RevokeInstanceIDs 是切换后要吊销接入身份的机器（管理员勾选，可空），与地址切换同一个事务；不能含目标机器
	RevokeInstanceIDs []uuid.UUID
}

// ServerCutoverResult 只陈述数据库已提交的地址切换，不表示真实客户端已经验收。
type ServerCutoverResult struct {
	ServerID         uuid.UUID
	TargetInstanceID uuid.UUID
	Updated          int
	// RevokedInstanceIDs 是这次一并吊销了身份的机器，没有为空
	RevokedInstanceIDs []uuid.UUID
}

func validateServerCutover(in *ServerCutoverInput) error {
	in.Reason = strings.TrimSpace(in.Reason)
	fields := map[string]string{}
	if in.RowVersion <= 0 {
		fields["row_version"] = serverRowVersionNeeded
	}
	if in.TargetInstanceID == uuid.Nil {
		fields["target_instance_id"] = "必须选择目标机器"
	}
	if strings.ContainsRune(in.Reason, 0) {
		fields["reason"] = serverNulMessage
	} else if utf8.RuneCountInString(in.Reason) > cutoverReasonMax {
		fields["reason"] = fmt.Sprintf("内容过长，最多允许 %d 个字符", cutoverReasonMax)
	}
	if len(in.Nodes) == 0 {
		fields["nodes"] = "至少选择一个节点"
	}
	seen := make(map[uuid.UUID]struct{}, len(in.Nodes))
	for i := range in.Nodes {
		n := &in.Nodes[i]
		n.FromHost = strings.TrimSpace(n.FromHost)
		n.ToHost = strings.TrimSpace(n.ToHost)
		key := fmt.Sprintf("nodes.%d", i)
		switch {
		case n.ID == uuid.Nil:
			fields[key+".id"] = "节点 id 不合法"
		case n.RowVersion <= 0:
			fields[key+".row_version"] = "必须提供正整数版本号"
		case n.FromHost == "":
			fields[key+".from_host"] = "必须提供当前地址"
		case n.ToHost == "" || len(n.ToHost) > nodeHostMax || !nodeValidHost(n.ToHost):
			fields[key+".to_host"] = "必须是有效的 IP 或 ASCII 主机名"
		case n.FromHost == n.ToHost:
			fields[key+".to_host"] = "新地址不能与当前地址相同"
		}
		if _, ok := seen[n.ID]; ok && n.ID != uuid.Nil {
			fields[key+".id"] = "同一节点不能重复提交"
		}
		seen[n.ID] = struct{}{}
	}
	revokeSeen := make(map[uuid.UUID]struct{}, len(in.RevokeInstanceIDs))
	for _, id := range in.RevokeInstanceIDs {
		_, dup := revokeSeen[id]
		revokeSeen[id] = struct{}{}
		switch {
		case id == uuid.Nil:
			fields["revoke_instance_ids"] = "机器 id 不合法"
		case id == in.TargetInstanceID:
			fields["revoke_instance_ids"] = "不能吊销目标机器"
		case dup:
			fields["revoke_instance_ids"] = "同一台机器不能重复提交"
		}
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return nil
}

func (s *Service) cutoverTargetReady(ctx context.Context, serverID, instanceID uuid.UUID, nodes []model.Node) error {
	instances, err := s.ServerInstances(ctx, serverID)
	if err != nil {
		return err
	}
	var target *InstanceView
	for i := range instances {
		if instances[i].ID == instanceID {
			target = &instances[i]
			break
		}
	}
	if target == nil {
		return errs.New(errs.NotFound)
	}
	fields := map[string]string{}
	if target.IdentityStatus != identityActive {
		fields["target_instance_id"] = "目标机器没有有效身份"
	} else if !target.Online {
		fields["target_instance_id"] = "目标机器已离线，请等心跳恢复后再切换"
	}
	facts := SessionTransportFacts{}
	if s.sessions != nil {
		facts = s.sessions.TransportFacts(serverID)[instanceID]
	}
	missing := map[string]struct{}{}
	for _, n := range nodes {
		if n.NodeType == nil {
			continue
		}
		for _, feature := range nodeFeatures(*n.NodeType, []byte(n.ProtocolConfig)) {
			if !slices.Contains(facts.Features, feature) {
				missing[feature] = struct{}{}
			}
		}
	}
	if len(missing) > 0 {
		codes := make([]string, 0, len(missing))
		for code := range missing {
			codes = append(codes, code)
		}
		slices.Sort(codes)
		fields["capabilities"] = "目标机器缺少节点所需能力：" + strings.Join(codes, "、")
	}
	if target.Nodes.ConfigFailed > 0 {
		fields["config"] = fmt.Sprintf("目标机器有 %d 个节点的当前配置应用失败", target.Nodes.ConfigFailed)
	} else if target.Nodes.Expected == 0 || target.Nodes.ConfigCurrent != target.Nodes.Expected || target.Nodes.ConfigLagging > 0 {
		fields["config"] = fmt.Sprintf("目标机器配置尚未全部应用：已应用 %d/%d，落后 %d", target.Nodes.ConfigCurrent, target.Nodes.Expected, target.Nodes.ConfigLagging)
	}
	if len(fields) > 0 {
		return &errs.Error{Code: errs.Conflict, Message: "目标机器尚未准备好，不能切换", Fields: fields}
	}
	return nil
}

// CutoverServer 原子切换同一逻辑服务器名下节点的地址；任一前提变化都整笔回滚。
func (s *Service) CutoverServer(ctx context.Context, serverID uuid.UUID, in ServerCutoverInput) (ServerCutoverResult, error) {
	if err := validateServerCutover(&in); err != nil {
		return ServerCutoverResult{}, err
	}
	ids := make([]uuid.UUID, len(in.Nodes))
	want := make(map[uuid.UUID]ServerCutoverNode, len(in.Nodes))
	for i, n := range in.Nodes {
		ids[i] = n.ID
		want[n.ID] = n
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	result := ServerCutoverResult{ServerID: serverID, TargetInstanceID: in.TargetInstanceID, Updated: len(in.Nodes), RevokedInstanceIDs: in.RevokeInstanceIDs}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		rows, err := s.repo.NodesByIDsForUpdate(ctx, ids)
		if err != nil {
			return err
		}
		if len(rows) != len(ids) {
			return errs.New(errs.NotFound)
		}
		for _, row := range rows {
			w := want[row.ID]
			switch {
			case row.ServerID == nil || *row.ServerID != serverID:
				return &errs.Error{Code: errs.Conflict, Message: "节点不属于这台服务器", Fields: map[string]string{"nodes": row.ID.String()}}
			case row.ServingStatus == NodeRetired:
				return &errs.Error{Code: errs.Conflict, Message: "已退役节点不能换机", Fields: map[string]string{"nodes": row.ID.String()}}
			case row.RowVersion != w.RowVersion:
				return nodeVersionConflict(row.RowVersion)
			case nodeStr(row.ServerHost) != w.FromHost:
				return &errs.Error{Code: errs.Conflict, Message: "节点当前地址已变化，请刷新后重试", Fields: map[string]string{"nodes": row.ID.String(), "server_host": nodeStr(row.ServerHost)}}
			}
		}
		if _, err := s.serverLockForWrite(ctx, serverID, in.RowVersion); err != nil {
			return err
		}
		if err := s.cutoverTargetReady(ctx, serverID, in.TargetInstanceID, rows); err != nil {
			return err
		}
		updates := make([]repo.NodeHostCutover, 0, len(rows))
		for _, row := range rows {
			w := want[row.ID]
			updates = append(updates, repo.NodeHostCutover{ID: row.ID, RowVersion: row.RowVersion, FromHost: w.FromHost, ToHost: w.ToHost})
		}
		updated, err := s.repo.CutoverNodeHosts(ctx, updates)
		if err != nil {
			return err
		}
		if updated != int64(len(updates)) {
			return inventoryConflict("节点事实已变化，请刷新后重试")
		}
		for _, row := range rows {
			w := want[row.ID]
			s.nodeChanged(ctx, realtime.OpUpdate, row.ID)
			if err := s.nodeAudit(ctx, "node.server_host_cutover", row.ID, map[string]any{
				"server_id": serverID.String(), "target_instance_id": in.TargetInstanceID.String(),
				"from_host": w.FromHost, "to_host": w.ToHost, "reason": in.Reason,
			}); err != nil {
				return err
			}
		}
		s.serverChanged(ctx, realtime.OpUpdate, serverID)
		if err := s.serverAudit(ctx, "server.cutover", serverID, map[string]any{
			"target_instance_id": in.TargetInstanceID.String(), "node_ids": ids, "reason": in.Reason,
			"revoke_instance_ids": in.RevokeInstanceIDs,
		}); err != nil {
			return err
		}
		// 勾选的旧机器在同一事务里吊销：任一台不属于这台服务器或已没有有效身份，整笔回滚（地址也不切）
		for _, id := range in.RevokeInstanceIDs {
			err := s.revokeInstanceLocked(ctx, serverID, id, map[string]any{"via": "server.cutover", "target_instance_id": in.TargetInstanceID.String()})
			switch {
			case errors.Is(err, errInstanceNotOnServer):
				return &errs.Error{Code: errs.Conflict, Message: "要吊销的机器不属于这台服务器", Fields: map[string]string{"revoke_instance_ids": id.String()}}
			case errors.Is(err, errInstanceNoIdentity):
				return &errs.Error{Code: errs.Conflict, Message: "要吊销的机器已经没有有效的接入身份，请刷新后重试", Fields: map[string]string{"revoke_instance_ids": id.String()}}
			case err != nil:
				return err
			}
		}
		s.MarkConfigChanged(ctx)
		s.MarkUsersChanged(ctx)
		s.MarkLinesChanged(ctx)
		return nil
	})
	if err != nil {
		return ServerCutoverResult{}, err
	}
	return result, nil
}

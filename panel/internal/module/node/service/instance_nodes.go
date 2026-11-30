package service

// 每台机器的节点状态汇总（server_instance_nodes，迁移 00131）：后台「机器」列表每台一行，回答「这台机器上的节点在不在跑、
// 配置跟没跟上」，不再只看服务器合并的那一份（多机时那份是最后一台写的为准）。

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// instanceNodeSummaries 读这台服务器各台机器报过的节点状态，按机器汇总；期望摘要与 ConfigLaggingCount 同一口径。
func (s *Service) instanceNodeSummaries(ctx context.Context, serverID uuid.UUID, instanceIDs []uuid.UUID) (map[uuid.UUID]InstanceNodeSummary, error) {
	states, err := s.repo.InstanceNodeStates(ctx, serverID)
	if err != nil {
		return nil, err
	}
	configs, skips, err := s.serverConfigsWithSkips(ctx, []uuid.UUID{serverID})
	if err != nil {
		return nil, err
	}
	desired := make(map[uuid.UUID]string)
	for _, doc := range configs[serverID] {
		desired[doc.NodeID] = doc.SHA256
	}
	skipped := make(map[uuid.UUID]struct{}, len(skips))
	for id := range skips {
		skipped[id] = struct{}{}
	}
	return summarizeInstanceNodes(instanceIDs, states, desired, skipped), nil
}

// summarizeInstanceNodes 是汇总的纯函数：
//   - 运行状态只数这台机器报过的节点；
//   - 配置按期望算：期望里的每个节点，这台机器回执的已应用摘要等于期望 → 跟上，否则（没回执、不同）→ 落后；
//     面板生成失败被跳过的节点对每台机器都算落后（节点端拿不到它的配置）；
//   - 装不上：这台机器报过失败、且失败的正是期望的那一版（旧的失败已被更新的版本取代，不再算）。
func summarizeInstanceNodes(instanceIDs []uuid.UUID, states []repo.InstanceNodeState, desired map[uuid.UUID]string, skipped map[uuid.UUID]struct{}) map[uuid.UUID]InstanceNodeSummary {
	type key struct{ inst, node uuid.UUID }
	byKey := make(map[key]repo.InstanceNodeState, len(states))
	out := make(map[uuid.UUID]InstanceNodeSummary, len(instanceIDs))
	for _, inst := range instanceIDs {
		out[inst] = InstanceNodeSummary{Expected: len(desired) + len(skipped), ConfigLagging: len(skipped)}
	}
	for _, st := range states {
		sum, ok := out[st.InstanceID]
		if !ok {
			continue
		}
		byKey[key{st.InstanceID, st.NodeID}] = st
		if st.RuntimeStatus != nil {
			switch *st.RuntimeStatus {
			case RuntimeRunning:
				sum.Running++
			case RuntimeDegraded:
				sum.Degraded++
			case RuntimeDown:
				sum.Down++
			}
		}
		if exp, want := desired[st.NodeID]; want && st.FailedSHA256 != nil && *st.FailedSHA256 == exp {
			sum.ConfigFailed++
		}
		out[st.InstanceID] = sum
	}
	for _, inst := range instanceIDs {
		sum := out[inst]
		for nodeID, exp := range desired {
			st, ok := byKey[key{inst, nodeID}]
			if ok && st.AppliedSHA256 != nil && *st.AppliedSHA256 == exp {
				sum.ConfigCurrent++
			} else {
				sum.ConfigLagging++
			}
		}
		out[inst] = sum
	}
	return out
}

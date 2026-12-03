package service

// hysteria2 端口跳跃的能力门：节点端在 Hello.features 里报了 FeatureHy2Hop 才会真的去听跳跃端口，
// 没报的服务器后台不许配跳跃端口，订阅也不出（旧节点端不听这些端口，客户端跳过去就断）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// FeatureHy2Hop 是「节点端会听 hysteria2 跳跃端口、任何一个听不上就报 port_in_use」的能力名（Hello.features）。
const FeatureHy2Hop = "hy2_hop"

// hy2HopField 是跳跃端口在表单与 422 里的路径。
const hy2HopField = "protocol_config.hop_ports"

// hy2HopSupported 报告这台服务器能不能用端口跳跃：至少一个在线会话，且每个在线实例都报了 FeatureHy2Hop（proto_gate.go 的 featureSupported）。
// 会话层没装配、服务器不在线都算不能（宁可不出，也不给听不到的端口）。
func (s *Service) hy2HopSupported(serverID uuid.UUID) bool {
	return s.featureSupported(serverID, FeatureHy2Hop)
}

// checkHy2Hop 是 claimNodePort 里跳跃端口的那一段（调用方已持服务器行锁）：
//   - 跳跃端口有变（CheckHop）时：服务器须支持端口跳跃，跳跃端口逐个过保留表；
//   - 只要本节点听 UDP：本节点的跳跃端口不能与同机别的节点的主端口（L4 冲突）或跳跃端口重叠，本节点的主端口也不能落在别人的跳跃端口上。
//
// 库里的唯一索引只管主端口，跳跃端口的冲突只能在这里按服务器行锁串行地查。
func (s *Service) checkHy2Hop(ctx context.Context, srv model.Server, c nodePortClaim) ([]string, error) {
	var warnings []string
	if len(c.HopPorts) > 0 && c.CheckHop {
		if !s.hy2HopSupported(c.ServerID) {
			return nil, inventoryInvalid(hy2HopField, "这台服务器的节点端不在线或还不支持端口跳跃：先升级节点端、等它连上面板，再填跳跃端口")
		}
		policy := defaultNodePortPolicy
		host := policy.panelHost(portCheckAddrs(c.Host, srv))
		for _, p := range c.HopPorts {
			warning, err := policy.checkReserved(p, host)
			if err != nil {
				// checkReserved 的错误键是 server_port，改挂到跳跃端口上
				var e *errs.Error
				if errors.As(err, &e) {
					return nil, inventoryInvalid(hy2HopField, "跳跃"+e.Fields["server_port"])
				}
				return nil, err
			}
			if warning != "" {
				warnings = append(warnings, "跳跃"+warning)
			}
		}
	}
	if !protocol.L4Conflicts(c.L4, protocol.ListenUDP) {
		return warnings, nil
	}
	rows, err := s.repo.NodeUDPPortClaims(ctx, c.ServerID, c.HopPorts, c.Exclude)
	if err != nil {
		return nil, err
	}
	if holder, port, ok := hy2HopOverlap(c, rows); ok {
		return nil, hy2HopConflict(port, holder)
	}
	return warnings, nil
}

// hy2HopOverlap 在同机别的节点里找与本次声明重叠的那个：返回占用者名字与冲突端口。
func hy2HopOverlap(c nodePortClaim, rows []repo.NodeUDPPortClaim) (string, int, bool) {
	mine := make(map[int]bool, len(c.HopPorts)+1)
	for _, p := range c.HopPorts {
		mine[p] = true
	}
	for _, row := range rows {
		if mine[row.Port] && protocol.L4Conflicts(row.L4, protocol.ListenUDP) {
			return row.Name, row.Port, true
		}
		for _, p := range protocol.NodeHopPorts(row.NodeType, json.RawMessage(row.ProtocolConfig), row.Port) {
			if mine[p] || p == c.Port {
				return row.Name, p, true
			}
		}
	}
	return "", 0, false
}

// hy2HopConflict 是跳跃端口与同机别的节点冲突的 409。
func hy2HopConflict(port int, holder string) error {
	head := fmt.Sprintf("端口 %d/UDP 已被同一服务器上的节点「%s」占用（主端口或跳跃端口）", port, holder)
	return &errs.Error{Code: errs.Conflict, Message: head + "，换一组跳跃端口或先退役占用的节点",
		Fields: map[string]string{hy2HopField: head}}
}

// gateHy2Hop 把所在服务器不支持端口跳跃的 hysteria2 候选节点的 hop_ports / hop_interval 从协议配置里去掉（原地改 rows，rows 是本次现读的）。
// 在投放装载时做（线路缓存 5 秒），节点端掉线或换回旧版后，最迟一个缓存周期订阅就不再出跳跃端口。
func gateHy2Hop(rows []repo.DeliveryNodeRow, supported func(uuid.UUID) bool) error {
	for i := range rows {
		row := &rows[i]
		if len(protocol.NodeHopPorts(row.NodeType, json.RawMessage(row.ProtocolConfig), row.Port)) == 0 || supported(row.ServerID) {
			continue
		}
		cfg := map[string]any{}
		if err := json.Unmarshal([]byte(row.ProtocolConfig), &cfg); err != nil {
			return fmt.Errorf("node: 节点 %s 的协议配置不是 JSON 对象: %w", row.ID, err)
		}
		delete(cfg, "hop_ports")
		delete(cfg, "hop_interval")
		b, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		row.ProtocolConfig = string(b)
	}
	return nil
}

package service

// Shadowsocks UDP over TCP 的能力门。
//
// client_udp_over_tcp 只进订阅、不下发节点（客户端参数）；客户端开了以后 UDP 改走 TCP 里的 sing UoT，
// 节点端要认 UoT 的魔术地址才转得出去。旧节点端不认：客户端的 UDP 全断。所以服务器上不是所有在线实例都报了
// FeatureSSUoT 时（判定同 featureSupported，服务器不在线也算不支持），线路里去掉这一项，客户端照常走原生 UDP；
// 不整条去掉节点，TCP 不受影响。

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// FeatureSSUoT 是「节点端 Shadowsocks（经典与 2022）认 sing UoT」的能力名（Hello.features），与 pdnd `panel/types.go` 同值。
const FeatureSSUoT = "ss_uot_v1"

const ssUoTKey = "client_udp_over_tcp"

// gateSSUoT 在服务器不支持时从候选节点的协议配置里去掉 client_udp_over_tcp；没开的节点不解析 JSON。
func gateSSUoT(rows []repo.DeliveryNodeRow, supported func(uuid.UUID) bool) error {
	for i := range rows {
		row := &rows[i]
		if protocol.CanonicalType(row.NodeType) != "shadowsocks" || !strings.Contains(row.ProtocolConfig, ssUoTKey) || supported(row.ServerID) {
			continue
		}
		cfg := map[string]any{}
		if err := json.Unmarshal([]byte(row.ProtocolConfig), &cfg); err != nil {
			return fmt.Errorf("node: 节点 %s 的协议配置不是 JSON 对象: %w", row.ID, err)
		}
		if _, ok := cfg[ssUoTKey]; !ok {
			continue
		}
		delete(cfg, ssUoTKey)
		b, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		row.ProtocolConfig = string(b)
	}
	return nil
}

// ssUoTSupported 报告这台服务器的在线实例是否都认 Shadowsocks UoT。
func (s *Service) ssUoTSupported(serverID uuid.UUID) bool {
	return s.featureSupported(serverID, FeatureSSUoT)
}

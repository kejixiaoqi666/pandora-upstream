package service

// 三协议（hy3、fless、fraw）的能力门（docs/protocols/integration.md 第 2 节）：节点端在 Hello.features 里报了
// 对应 proto_*_v1 才会跑这个入站。判定与 hy2_hop 同口径：至少一个在线会话，且每个在线实例都报了。
// 不支持时：新建、绑定 / 改绑、改协议回 422 node_type，上线回 409；下发与订阅把这类节点剔掉（存储不变，能力恢复后照常）。
// fraw 的 mode=media 另要 fraw_media_v1（docs/protocols/fraw.md 5.2）：媒体模式两端必须一致，旧节点端不会跑。

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 三协议的能力名，与 pdnd `panel/types.go` 同值。
const (
	FeatureProtoHY3   = "proto_hy3_v1"
	FeatureProtoFless = "proto_fless_v1"
	FeatureProtoFraw  = "proto_fraw_v1"
	FeatureFrawMedia  = "fraw_media_v1"
)

// protoFeatures 是要节点能力才能投放的协议 → 能力名。
var protoFeatures = map[string]string{"hy3": FeatureProtoHY3, "fless": FeatureProtoFless, "fraw": FeatureProtoFraw}

// gatedFeatures 是按「服务器全部在线实例都报了」判定的能力；集合翻转时要重算下发（session.go）。
var gatedFeatures = []string{FeatureHy2Hop, FeatureProtoHY3, FeatureProtoFless, FeatureProtoFraw, FeatureFrawMedia, FeatureSSUoT, FeatureBandwidthLimit, FeatureRuleSets,
	FeatureOutboundGroup, FeatureSendThrough, FeatureListenIP, FeatureSniff, FeatureRealitySIDMark, FeatureChainExternal, FeatureOutboundProto}

// nodeProtoUnsupportedMsg 是服务器不支持该协议时给后台看的原因。
const nodeProtoUnsupportedMsg = "这台服务器的节点端版本不支持这个协议（要求服务器上所有在线机器都升级到支持它的版本）"

// featureSupported 报告服务器能不能用某能力：至少一个在线会话，且每个在线实例都报了。
// 会话层没装配、服务器不在线都算不能。
func (s *Service) featureSupported(serverID uuid.UUID, feature string) bool {
	if s.sessions == nil {
		return false
	}
	facts := s.sessions.TransportFacts(serverID)
	if len(facts) == 0 {
		return false
	}
	for _, f := range facts {
		if !slices.Contains(f.Features, feature) {
			return false
		}
	}
	return true
}

// nodeFeatures 是跑这个节点要的能力：协议本身的 proto_*_v1，fraw 媒体模式再加 fraw_media_v1。
// config 是协议配置或配置文档的 JSON 对象（两种形状的 mode 同键同值）；解析不了按没有 mode 算，配置校验另有地方拦。
func nodeFeatures(nodeType string, config []byte) []string {
	nodeType = protocol.CanonicalType(nodeType)
	feature, gated := protoFeatures[nodeType]
	if !gated {
		return nil
	}
	out := []string{feature}
	if nodeType == "fraw" {
		var probe struct {
			Mode string `json:"mode"`
		}
		if json.Unmarshal(config, &probe) == nil && probe.Mode == "media" {
			out = append(out, FeatureFrawMedia)
		}
	}
	return out
}

// protoSupported 报告这台服务器能不能跑这个节点；不需要能力的协议恒为真。
func (s *Service) protoSupported(serverID uuid.UUID, nodeType string, config []byte) bool {
	for _, feature := range nodeFeatures(nodeType, config) {
		if !s.featureSupported(serverID, feature) {
			return false
		}
	}
	return true
}

// checkProtoServable 是新建、绑定 / 改绑、改协议或改到需要新能力的配置时的门：服务器不支持就 422 node_type。没绑服务器不查。
func (s *Service) checkProtoServable(serverID *uuid.UUID, nodeType string, config []byte) error {
	if serverID == nil || s.protoSupported(*serverID, nodeType, config) {
		return nil
	}
	return errs.Invalid(map[string]string{"node_type": nodeProtoUnsupportedMsg})
}

// needsNewFeatures 报告这次修改是否多要了能力（换协议、fraw 改成媒体模式）；没多要的修改不重查，
// 免得服务器暂时离线时连无关字段都改不了。
func needsNewFeatures(oldType string, oldConfig []byte, newType string, newConfig []byte) bool {
	before := nodeFeatures(oldType, oldConfig)
	for _, feature := range nodeFeatures(newType, newConfig) {
		if !slices.Contains(before, feature) {
			return true
		}
	}
	return false
}

// applyFlessScope 给非对称 Fless 写 scope（不存库，按节点 id 派生）；配置文档与订阅线路各调一次，值相同。
func applyFlessScope(nodeID uuid.UUID, nodeType string, cfg map[string]any) {
	if protocol.CanonicalType(nodeType) == "fless" && cfg["topology"] == "asymmetric" {
		cfg["scope"] = protocol.FlessScope(nodeID)
	}
}

// sessionsGatedFeatures 在登记锁内算实例集合共同具备的门禁能力（排序后拼接），不取会话锁。
// 退出中的实例留到 unregister 移除时再算恢复，避免漏掉恢复重算。
func sessionsGatedFeatures(instances map[uuid.UUID]*Session) string {
	if len(instances) == 0 {
		return ""
	}
	var common []string
	for _, f := range gatedFeatures {
		all := true
		for _, s := range instances {
			if !slices.Contains(s.features, f) {
				all = false
				break
			}
		}
		if all {
			common = append(common, f)
		}
	}
	sort.Strings(common)
	return strings.Join(common, ",")
}

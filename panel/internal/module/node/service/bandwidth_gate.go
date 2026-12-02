package service

import (
	"encoding/json"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
)

// FeatureBandwidthLimit 是节点端认配置文档顶层 bandwidth_limit_mbps（节点总带宽，批 2b）的能力名，
// 与 pdnd `panel/types.go` 同值。旧节点端非严格入站会忽略它（照旧不限），fless / fraw 严格入站会整份拒收，
// 所以服务器不是每台在线机器都支持时，下发前去掉这个键（照常下发、不限），存储配置不变。
const FeatureBandwidthLimit = "bandwidth_limit_v1"

// docUsesBandwidthLimit 报告配置文档顶层有没有设节点总带宽（下发前设门用）。解析不了按没有算。
func docUsesBandwidthLimit(doc []byte) bool {
	var probe map[string]json.RawMessage
	if json.Unmarshal(doc, &probe) != nil {
		return false
	}
	raw, ok := probe[protocol.BandwidthLimitKey]
	return ok && string(raw) != "null"
}

// stripBandwidthLimit 返回去掉顶层节点总带宽键的配置文档（新切片，不改入参：文档可能被别处共用）。
func stripBandwidthLimit(doc []byte) ([]byte, error) {
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(doc, &cfg); err != nil {
		return nil, err
	}
	delete(cfg, protocol.BandwidthLimitKey)
	return json.Marshal(cfg)
}

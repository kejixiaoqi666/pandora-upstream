package protocol

// 节点总带宽上限：所有协议通用的可选字段，存 protocol_config（不加列，和已部署面板写下的数据同形）。
// 原样进节点配置文档顶层 bandwidth_limit_mbps，节点端（pdnd kernel/node_bandwidth.go）给这个入站的
// 全部上游连接共用一个令牌桶，上下行合计；和按用户的限速（套餐限速、节点级 speed_limit_kbps）叠加，取最严的。
// 服务器上不是每台在线机器都支持时，下发前去掉这个键（node/service/config_docs.go 的去键降级门，能力 bandwidth_limit_v1）。

// BandwidthLimitKey 是协议配置与节点配置文档里的节点总带宽键（Mbps）。
const BandwidthLimitKey = "bandwidth_limit_mbps"

// BandwidthLimitMax 是总带宽上限的最大取值（Mbps，即 100 Gbps），与节点端 nodeBandwidthMaxMbps 同值。
const BandwidthLimitMax = 100_000

const bandwidthLimitHint = "这个节点上全部用户合计的速度上限（上下行合计，Mbps，1000 = 1 Gbps），给共享带宽的机器用。和套餐限速叠加，取最严的。留空不限。"

// withBandwidthLimit 给 schema 补上节点总带宽：允许的键、类型与说明。
func withBandwidthLimit(s Schema) Schema {
	s.AllowedProperties = append(append([]string(nil), s.AllowedProperties...), BandwidthLimitKey)
	types := cloneStringMap(s.PropertyTypes)
	types[BandwidthLimitKey] = "number"
	s.PropertyTypes = types
	hints := cloneStringMap(s.Hints)
	hints[BandwidthLimitKey] = bandwidthLimitHint
	s.Hints = hints
	return s
}

// bandwidthLimitFields 是节点总带宽在表单里的字段（高级参数，默认折叠）。
func bandwidthLimitFields() []FormField {
	return []FormField{{Path: BandwidthLimitKey, Label: "节点总带宽上限（Mbps）", Advanced: true, Placeholder: "留空不限，如 300"}}
}

// takeBandwidthLimit 把总带宽从内核形状里取走并校验（不交给严格解码），返回错误字段（键用表单路径）。
// 口径与节点端 nodeBandwidthMbps 一致：1 到 BandwidthLimitMax 的整数，null 算没填。
func takeBandwidthLimit(kernelShape map[string]any) map[string]string {
	raw, present := kernelShape[BandwidthLimitKey]
	if !present {
		return nil
	}
	delete(kernelShape, BandwidthLimitKey)
	if raw == nil {
		return nil
	}
	n, ok := raw.(float64)
	if !ok || n != float64(int64(n)) || n < 1 || n > BandwidthLimitMax {
		return map[string]string{"protocol_config." + BandwidthLimitKey: "必须是 1 到 100000 之间的整数（Mbps）；不限请留空"}
	}
	return nil
}

package protocol

// 节点总带宽上限（升级计划批 2b）：所有协议通用的可选字段，存 protocol_config（同监听 IP，无迁移）。
// 原样进节点配置文档顶层 bandwidth_limit_mbps，节点端（pdnd kernel/node_bandwidth.go）给这个入站的
// 全部上游连接共用一个令牌桶，上下行合计；和按用户的限速（套餐限速、节点级 speed_limit_kbps）叠加，取最严的。
// 只给共享带宽的机器配；留空不限，节点端零开销。

// BandwidthLimitKey 是协议配置与节点配置文档里的节点总带宽键（Mbps）。
const BandwidthLimitKey = "bandwidth_limit_mbps"

// BandwidthLimitMax 是总带宽上限的最大取值（Mbps，即 100 Gbps），与节点端同值。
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
// 口径与节点端 nodeBandwidthMbps 一致：1 到 BandwidthLimitMax 的整数，nil 算没填。
func takeBandwidthLimit(kernelShape map[string]any) map[string]string {
	raw, present := kernelShape[BandwidthLimitKey]
	if !present {
		return nil
	}
	delete(kernelShape, BandwidthLimitKey)
	if msg := bandwidthLimitProblem(raw); msg != "" {
		return map[string]string{"protocol_config." + BandwidthLimitKey: msg}
	}
	return nil
}

// bandwidthLimitProblem 返回总带宽取值的问题，没问题回空串。
func bandwidthLimitProblem(raw any) string {
	if raw == nil {
		return ""
	}
	n, ok := raw.(float64)
	if !ok || n != float64(int64(n)) || n < 1 || n > BandwidthLimitMax {
		return "必须是 1 到 100000 之间的整数（Mbps）；不限请留空"
	}
	return ""
}

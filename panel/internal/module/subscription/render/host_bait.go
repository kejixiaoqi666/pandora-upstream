package render

import "strings"

// 观察组诱饵（security 模块的观察组，迁移 00213）：组内订阅拉到的线路里，地址命中组配置的真地址时换成诱饵地址（端口可一并换）。
// 各组配不同的诱饵（指向同一节点的不同 IP），哪个诱饵被封就指向哪一组；查清后把正常用户放回，下次拉取拿回真地址。

// WithHostBait 返回把地址换成诱饵的线路副本：bait 按小写真地址回答诱饵地址与端口（端口 0 表示不换）。
// 只读 nodes，没有命中时原样返回同一切片。
func WithHostBait(nodes []Node, bait func(host string) (string, int, bool)) []Node {
	if bait == nil {
		return nodes
	}
	var out []Node
	for i, n := range nodes {
		host, port, ok := bait(strings.ToLower(strings.TrimSpace(n.Host)))
		if !ok {
			continue
		}
		if out == nil {
			out = append(make([]Node, 0, len(nodes)), nodes...)
		}
		out[i].Host = host
		if port > 0 {
			out[i].Port = port
		}
	}
	if out == nil {
		return nodes
	}
	return out
}

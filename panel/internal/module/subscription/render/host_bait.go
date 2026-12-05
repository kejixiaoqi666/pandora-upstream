package render

import "strings"

// 观察组诱饵（security 模块的观察组，迁移 00217）：组内订阅拉到的线路里，地址命中组配置的真地址时换成诱饵地址（端口可一并换）。
// 各组配不同的诱饵（指向同一节点的不同 IP），哪个诱饵被封就指向哪一组；查清后把正常用户放回，下次拉取拿回真地址。
//
// 只换连接地址，不换握手里的名字：没配 server_name 时客户端拿连接地址当 SNI、没配 host 时 HTTP 类传输的 Host
// （与 gRPC 的 :authority）也回落到连接地址，换成诱饵后证书校验与节点端的 Host 校验都会失败，组里的正常用户就连不上了。
// 所以命中的线路在 Config 副本里把原来的地址钉成 server_name（REALITY 的 SNI 是借用站点，不动）与 host。

// WithHostBait 返回把地址换成诱饵的线路副本：bait 按小写真地址回答诱饵地址与端口（端口 0 表示不换）。
// 只读 nodes（可能被缓存共享），改动的线路换一份新的 Config；没有命中时原样返回同一切片。
func WithHostBait(nodes []Node, bait func(host string) (string, int, bool)) []Node {
	if bait == nil {
		return nodes
	}
	var out []Node
	for i, n := range nodes {
		orig := strings.TrimSpace(n.Host)
		host, port, ok := bait(strings.ToLower(orig))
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
		out[i].Config = pinBaitNames(n.Config, orig)
	}
	if out == nil {
		return nodes
	}
	return out
}

// pinBaitNames 复制 cfg，把空着的 server_name（非 REALITY）与 host 填成原来的连接地址。
func pinBaitNames(cfg map[string]any, orig string) map[string]any {
	out := make(map[string]any, len(cfg)+2)
	for k, v := range cfg {
		out[k] = v
	}
	reality := strings.EqualFold(strings.TrimSpace(cfgStr(cfg, "security", "")), "reality")
	if !reality && strings.TrimSpace(cfgStr(cfg, "server_name", "")) == "" {
		out["server_name"] = orig
	}
	if strings.TrimSpace(cfgStr(cfg, "host", "")) == "" {
		out["host"] = orig
	}
	return out
}

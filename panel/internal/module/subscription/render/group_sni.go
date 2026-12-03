package render

import "strings"

// 内鬼组专用 SNI：内鬼组切到「真线路 + 专用 SNI」模式时，每台 Reality 节点 server_names 的最后一个只发给内鬼组，
// 其他人只在前面几个里分。墙按 SNI 封、或有人带着这个 SNI 来连，就指向内鬼组；内鬼组照常带专属 short_id 时，节点日志那一行同时记下握手 SNI。
// 只有两个以上 server_names 的节点才分得开，只有一个的原样不动。管理员启用前先给节点在末尾加一个专用 SNI。

// WithGroupSNI 返回改好 server_names 的线路副本：insider 为真只留最后一个，否则去掉最后一个。只读 nodes，改动的线路换新 Config。
func WithGroupSNI(nodes []Node, insider bool) []Node {
	var out []Node
	for i, n := range nodes {
		if !sidMarkTypes[n.Type] || !strings.EqualFold(strings.TrimSpace(cfgStr(n.Config, "security", "")), "reality") {
			continue
		}
		names := cfgStrings(n.Config, "server_names")
		if len(names) < 2 {
			continue
		}
		keep := names[:len(names)-1]
		if insider {
			keep = names[len(names)-1:]
		}
		if out == nil {
			out = append(make([]Node, 0, len(nodes)), nodes...)
		}
		cfg := make(map[string]any, len(n.Config))
		for k, v := range n.Config {
			cfg[k] = v
		}
		list := make([]any, len(keep))
		for j, s := range keep {
			list[j] = s
		}
		cfg["server_names"] = list
		out[i].Config = cfg
	}
	if out == nil {
		return nodes
	}
	return out
}

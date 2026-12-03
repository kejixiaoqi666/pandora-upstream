package render

import "strings"

// 节点地址替换映射：订阅后台配置的「查找 → 替换」，把节点 server 地址（域名或 IP）换成另一个地址。
// 在前处理里对过滤后的节点副本做一次精确匹配（不区分大小写，只换 Host，不链式替换），
// 所以传入的共享节点不被改动；SNI、规则、分组都不受影响。

// applyHostRewrites 改 nodes 里命中的 Host。nodes 必须是调用方自己的副本（filterNodes 的返回值）。
func applyHostRewrites(nodes []Node, rewrites map[string]string) {
	if len(rewrites) == 0 {
		return
	}
	for i := range nodes {
		if to, ok := rewrites[strings.ToLower(nodes[i].Host)]; ok {
			nodes[i].Host = to
		}
	}
}

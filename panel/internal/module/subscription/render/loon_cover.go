package render

// Loon 的伪装域名：节点 server 写伪装域名，订阅文件的 [Host] 段用「域名 = server:<DoH 地址>」指定它只经这个用户专属的
// 私有 DoH 解析。依据 Loon 文档（nsloon.app 的 Subscription Node Configuration）：订阅文件可以带 [Host] 与 [Proxy] 段，
// 订阅节点的服务器域名解析先看订阅文件的 [Host]；一旦选定了节点专用的 DNS，解析失败不会回落到下一层配置，所以私有 DoH 不通时
// 连不上、不会把握手发给伪装域名背后的真实站点。没有伪装域名时仍是原来只有节点行的无分段写法，输出不变。

import (
	"slices"
	"strings"
)

// withLoonCoverHost 把节点行包成带 [Host]、[Proxy] 两段的订阅文件；没有伪装域名时原样返回。
func withLoonCoverHost(body []byte, used map[string]struct{}, dohURL string) []byte {
	if len(used) == 0 {
		return body
	}
	names := make([]string, 0, len(used))
	for n := range used {
		names = append(names, n)
	}
	slices.Sort(names)
	var b strings.Builder
	b.WriteString("[Host]\n")
	for _, n := range names {
		b.WriteString(n + " = server:" + dohURL + "\n")
	}
	b.WriteString("\n[Proxy]\n")
	b.Write(body)
	return []byte(b.String())
}

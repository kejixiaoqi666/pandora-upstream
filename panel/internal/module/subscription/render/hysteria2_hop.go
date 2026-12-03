package render

// hysteria2 端口跳跃的客户端写法（只出官方文档与源码确认过的格式，拿不准的格式一律不出）：
//   - Clash Meta（mihomo）：ports 字符串（a-b,c），hop-interval 整秒数（mihomo 按无符号整数解析，"30s" 解析失败）；
//   - sing-box 1.11+：server_ports 数组（"a:b"，单个端口写成 "c:c"），与 server_port 互斥要删掉主端口，hop_interval 时长串；
//     内核版本认不出或低于 1.11 不出（老核心见到未知字段整份配置失败）；
//   - hysteria2:// 链接、Stash：未经真机确认，不出。
// 跳跃端口能不能出由面板投放侧按节点端能力决定（不支持的服务器、中转线在 Config 里就没有 hop_ports）。

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// hy2HopRanges 把 hop_ports（面板已校验：逗号分隔的端口或 a-b 区间）拆成闭区间；没填或任一段读不懂回 nil（整组不出）。
func hy2HopRanges(cfg map[string]any) [][2]int {
	raw := strings.TrimSpace(cfgStr(cfg, "hop_ports", ""))
	if raw == "" {
		return nil
	}
	var out [][2]int
	for _, part := range strings.Split(raw, ",") {
		lo, hi, found := strings.Cut(strings.TrimSpace(part), "-")
		if !found {
			hi = lo
		}
		a, err1 := strconv.Atoi(strings.TrimSpace(lo))
		b, err2 := strconv.Atoi(strings.TrimSpace(hi))
		if err1 != nil || err2 != nil || a < 1 || b > 65535 || a > b {
			return nil
		}
		out = append(out, [2]int{a, b})
	}
	return out
}

// hy2HopSeconds 把 hop_interval（Go 时长，面板已校验为整秒）读成秒数；没填或读不懂回 0（交客户端缺省）。
func hy2HopSeconds(cfg map[string]any) int {
	raw := strings.TrimSpace(cfgStr(cfg, "hop_interval", ""))
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < time.Second || d%time.Second != 0 {
		return 0
	}
	return int(d / time.Second)
}

// clashHy2Hop 给 Clash Meta 的 hysteria2 代理写跳跃端口；主端口也放进 ports（节点端主端口与跳跃端口都听，mihomo 有 ports 时只在 ports 里选）。
func clashHy2Hop(p map[string]any, n Node) {
	ranges := hy2HopRanges(n.Config)
	if len(ranges) == 0 {
		return
	}
	parts := []string{strconv.Itoa(n.Port)}
	for _, r := range ranges {
		if r[0] == r[1] {
			parts = append(parts, strconv.Itoa(r[0]))
		} else {
			parts = append(parts, strconv.Itoa(r[0])+"-"+strconv.Itoa(r[1]))
		}
	}
	p["ports"] = strings.Join(parts, ",")
	if sec := hy2HopSeconds(n.Config); sec > 0 {
		p["hop-interval"] = sec
	}
}

// singboxHy2Hop 给 sing-box 的 hysteria2 出站写跳跃端口；ua 里的内核低于 1.11 或认不出时不写。
func singboxHy2Hop(o map[string]any, n Node, ua string) {
	if n.Type != "hysteria2" {
		return
	}
	major, minor, ok := singboxCoreVersion(ua)
	if !ok || major < 1 || (major == 1 && minor < 11) {
		return
	}
	ranges := hy2HopRanges(n.Config)
	if len(ranges) == 0 {
		return
	}
	// 有 server_ports 时 sing-box 只在其中选端口：主端口也放进去，与 Clash Meta 同口径
	list := []string{fmt.Sprintf("%d:%d", n.Port, n.Port)}
	for _, r := range ranges {
		list = append(list, fmt.Sprintf("%d:%d", r[0], r[1]))
	}
	delete(o, "server_port")
	o["server_ports"] = list
	if sec := hy2HopSeconds(n.Config); sec > 0 {
		o["hop_interval"] = fmt.Sprintf("%ds", sec)
	}
}

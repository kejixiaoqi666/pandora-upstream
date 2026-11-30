package fwhelper

import (
	"fmt"
	"strings"
)

const (
	synOnly = "tcp flags & (syn|ack) == syn"
	// elemsPerLine 控制一条 add element 命令放多少个元素；整个脚本仍是一个事务。
	elemsPerLine = 500
)

type family struct {
	ip      string // nft 里的地址匹配关键字
	suffix  string // 集合名后缀
	addrTyp string
	// scanKey 是端口扫描检测集合里的键。IPv6 取 /64（与节点的来源口径一致）：扫描器在自己的 /64 里换地址换不掉标记。
	scanKey string
}

var families = []family{
	{ip: "ip", suffix: "4", addrTyp: "ipv4_addr", scanKey: "ip saddr"},
	{ip: "ip6", suffix: "6", addrTyp: "ipv6_addr", scanKey: "ip6 saddr & ffff:ffff:ffff:ffff::"},
}

// Render 生成整份 nft 脚本。脚本是一个事务（nft -f 要么全部生效要么全部不生效）：
// 先用 add 建表、集合、链、计数器（已存在且定义一致时什么都不做，所以检测用的动态集合与里面已标记的来源会保留），
// 再清空静态集合与规则链并重填。集合定义是固定的：参数（速率、有效期）只写在规则里，不写在集合定义里，
// 这样改参数不会和已有集合冲突。
func Render(c *Compiled) string {
	var b strings.Builder
	t := "inet " + TableName
	fmt.Fprintf(&b, "add table %s\n", t)
	if !c.Enabled {
		fmt.Fprintf(&b, "delete table %s\n", t)
		return b.String()
	}
	renderDefinitions(&b, t)
	renderFlush(&b, t)
	renderElements(&b, t, c)
	renderRules(&b, t, c)
	return b.String()
}

// RenderReset 是「已有表的集合定义和这一版助手不一致」时的退路：先删表再整体重建（已标记的来源会丢）。
func RenderReset(c *Compiled) string {
	t := "inet " + TableName
	return fmt.Sprintf("add table %s\ndelete table %s\n", t, t) + Render(c)
}

func renderDefinitions(b *strings.Builder, t string) {
	fmt.Fprintf(b, "add set %s served { type inet_service; }\n", t)
	fmt.Fprintf(b, "add set %s nodeports { type inet_service; }\n", t)
	for _, f := range families {
		fmt.Fprintf(b, "add set %s never%s { type %s; flags interval; }\n", t, f.suffix, f.addrTyp)
		fmt.Fprintf(b, "add set %s deny%s { type %s; flags interval,timeout; }\n", t, f.suffix, f.addrTyp)
		fmt.Fprintf(b, "add set %s fast%s { type %s; flags dynamic,timeout; timeout 1m; size 65536; }\n", t, f.suffix, f.addrTyp)
		fmt.Fprintf(b, "add set %s slow%s { type %s; flags dynamic,timeout; timeout 10m; size 65536; }\n", t, f.suffix, f.addrTyp)
		fmt.Fprintf(b, "add set %s scanners%s { type %s; flags dynamic,timeout; timeout 10m; size 65536; }\n", t, f.suffix, f.addrTyp)
	}
	for _, name := range []string{"deny_dropped", "scan_flagged"} {
		fmt.Fprintf(b, "add counter %s %s\n", t, name)
	}
	fmt.Fprintf(b, "add chain %s in { type filter hook prerouting priority -300; policy accept; }\n", t)
}

func renderFlush(b *strings.Builder, t string) {
	fmt.Fprintf(b, "flush chain %s in\n", t)
	fmt.Fprintf(b, "flush set %s served\n", t)
	fmt.Fprintf(b, "flush set %s nodeports\n", t)
	for _, f := range families {
		fmt.Fprintf(b, "flush set %s never%s\n", t, f.suffix)
		fmt.Fprintf(b, "flush set %s deny%s\n", t, f.suffix)
	}
}

func renderElements(b *strings.Builder, t string, c *Compiled) {
	addElements(b, t, "served", portStrings(c.Served))
	addElements(b, t, "nodeports", portStrings(c.Node))
	for i, ps := range [][]string{prefixStrings(c.Never4), prefixStrings(c.Never6)} {
		addElements(b, t, "never"+families[i].suffix, ps)
	}
	for i, es := range [][]DenyElem{c.Deny4, c.Deny6} {
		items := make([]string, len(es))
		for j, e := range es {
			items[j] = fmt.Sprintf("%s timeout %ds", e.Prefix, int(e.TTL.Seconds()))
		}
		addElements(b, t, "deny"+families[i].suffix, items)
	}
}

func portStrings(ports []uint16) []string {
	out := make([]string, len(ports))
	for i, p := range ports {
		out[i] = fmt.Sprintf("%d", p)
	}
	return out
}

func prefixStrings[P fmt.Stringer](ps []P) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.String()
	}
	return out
}

func addElements(b *strings.Builder, t, set string, items []string) {
	for len(items) > 0 {
		n := min(len(items), elemsPerLine)
		fmt.Fprintf(b, "add element %s %s { %s }\n", t, set, strings.Join(items[:n], ", "))
		items = items[n:]
	}
}

func renderRules(b *strings.Builder, t string, c *Compiled) {
	for _, f := range families {
		fmt.Fprintf(b, "add rule %s in %s saddr @never%s accept\n", t, f.ip, f.suffix)
	}
	// deny 只丢打到节点服务端口的新连接：本机的 ssh、别的服务、经本机转发的流量都不受影响。
	for _, f := range families {
		fmt.Fprintf(b, "add rule %s in %s tcp dport @nodeports %s saddr @deny%s counter name deny_dropped drop\n", t, synOnly, f.ip, f.suffix)
	}
	if !c.Scan.Enabled {
		return
	}
	// 扫描判定只标记不丢（见 Scan 的说明）。
	unserved := synOnly + " tcp dport != @served"
	for _, f := range families {
		flag := fmt.Sprintf("add @scanners%s { %s timeout %ds } counter name scan_flagged", f.suffix, f.scanKey, c.Scan.TTLSec)
		fmt.Fprintf(b, "add rule %s in %s add @fast%s { %s limit rate over %d/second burst %d packets } %s\n",
			t, unserved, f.suffix, f.scanKey, c.Scan.FastRate, c.Scan.FastBurst, flag)
		fmt.Fprintf(b, "add rule %s in %s add @slow%s { %s limit rate over %d/minute burst %d packets } %s\n",
			t, unserved, f.suffix, f.scanKey, c.Scan.SlowPerMin, c.Scan.SlowBurst, flag)
	}
}

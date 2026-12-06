package kernel

// 内核层防火墙助手的节点侧（DEF-503，设计见 docs/node-defense/ADR-001-port-scan-detection.md 与 DESIGN.md 第 4 节）。
//
// 这一半只做纯计算：把「本机配置、各面板下发的 L4/L5 规则、认证成功过的来源、自己在服务的端口」合成助手认的规则文件内容
// （fwhelper.Rules）。文件的读写、助手快照的读取与上报在 defense_fw_run.go。
//
// 原则：
//   - 内核里能做的处置不比进程内多：只有该级开关是 enforce、且规则不是「只观察」的丢弃规则才进 deny 集合；monitor 只记不丢；
//   - deny 只丢打到节点服务端口的新连接，合计覆盖面有上限（fwhelper.MaxDenyCover4/6）；端口扫描判定在内核里只标记、不丢；
//   - never-block 在内核里同样生效：本机、内网、链路本地、本机配置 never_block、认证成功过的来源；内核先放行它们，再看 deny 与扫描判定；
//   - 一切上限收紧到助手的上限之内，超出就截断而不是让整份文件被拒绝（被拒绝等于内核层整个不更新）。

import (
	"net/netip"
	"sort"
	"time"

	"github.com/aegispanel/nodeapi/defrules"

	"github.com/aegispanel/nodeagent/fwhelper"
)

// fwAlwaysNever 是内核里永远放行的网段，与进程内 neverBlocked 对内网/本机的口径一致。
var fwAlwaysNever = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// fwInputs 是合成规则文件需要的全部输入。
type fwInputs struct {
	Cfg    *DefenseConfig
	Now    time.Time
	Served []int
	// Good 是认证成功过的来源键（IPv4 单地址，IPv6 为 /64 的网络地址）。
	Good []netip.Addr
	// Entries 是各面板规则表里此刻没过期的规则。
	Entries []defrules.Entry
}

// fwActive 报告内核层此刻是否应该工作：本机配置打开，且 L4 或 L5 至少一个不是 off（effective 已经把总开关算进去了：总开关 off 时两级都是 off）。
func fwActive(cfg *DefenseConfig) bool {
	return cfg.KernelFW && (cfg.effective(LevelL4) != DefenseOff || cfg.effective(LevelL5) != DefenseOff)
}

// buildFirewallRules 合成规则文件内容。Seq 不在这里设：调用方比较内容有没有变化之后才递增。
// 不活跃时返回 Enabled=false 的规则（助手据此把表整个删掉）。
// truncated 是「放行名单被截断」：调用方据此记日志（运维必须知道内核层此刻不再丢包）；
// overCover 是因合计覆盖面超过上限而没进内核的 deny 条数，调用方同样要记日志。
func buildFirewallRules(in fwInputs) (r fwhelper.Rules, truncated bool, overCover int) {
	r = fwhelper.Rules{
		Version:     fwhelper.Version,
		ServedPorts: []int{},
		NeverBlock:  []string{},
		Deny:        []fwhelper.Deny{},
	}
	if !fwActive(in.Cfg) {
		return r, false, 0
	}
	r.Enabled = true
	r.ServedPorts = capInts(in.Served, fwhelper.MaxServedPorts)

	l4 := in.Cfg.effective(LevelL4)
	r.Scan = fwhelper.DefaultScan()
	r.Scan.Enabled = l4 != DefenseOff && len(r.ServedPorts) > 0
	r.NeverBlock, truncated = fwNeverBlock(in.Cfg, in.Good)
	r.Deny, overCover = fwDeny(in)
	if truncated {
		// fail-safe：认证来源多到放不进助手的上限时，被挤掉的那些在内核里没有豁免，
		// 而 deny 照样会丢它们的新连接——这违反 I1（已认证来源不中断）。
		// 与其赌「溢出的恰好不在 deny 里」，不如这一轮整层不丢：只标记、不丢包。
		// 进程内的防御不受影响（它自己按来源判，没有这个上限）。
		r.Deny = []fwhelper.Deny{}
	}
	return r, truncated, overCover
}

func capInts(in []int, n int) []int {
	out := append([]int{}, in...)
	sort.Ints(out)
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// fwNeverBlock 先放固定网段与本机配置，再放认证成功过的来源（排序后截断到助手的上限）。
// 第二个返回值表示「有认证来源因上限被挤掉」：调用方据此退化成只标记不丢（见 buildFirewallRules）。
func fwNeverBlock(cfg *DefenseConfig, good []netip.Addr) (out []string, truncated bool) {
	seen := map[netip.Prefix]bool{}
	out = make([]string, 0, len(fwAlwaysNever)+len(cfg.NeverBlock)+len(good))
	add := func(p netip.Prefix) bool {
		p = p.Masked()
		if !p.IsValid() || seen[p] {
			return true
		}
		if len(out) >= fwhelper.MaxNeverBlock {
			return false
		}
		seen[p] = true
		out = append(out, p.String())
		return true
	}
	for _, p := range fwAlwaysNever {
		add(p)
	}
	for _, p := range cfg.NeverBlock {
		add(p)
	}
	for _, p := range cfg.Infrastructure {
		add(p)
	}
	for _, p := range proxyProtocolPrefixes(cfg) {
		add(p)
	}
	srcs := append([]netip.Addr(nil), good...)
	sort.Slice(srcs, func(i, j int) bool { return srcs[i].Less(srcs[j]) })
	for _, a := range srcs {
		a = a.Unmap().WithZone("")
		var p netip.Prefix
		switch {
		case a.Is4():
			p = netip.PrefixFrom(a, 32)
		case a.Is6():
			p = netip.PrefixFrom(a, 64)
		default:
			continue
		}
		if !add(p) {
			truncated = true
		}
	}
	return out, truncated
}

// fwDeny 把规则表里该进内核的条目转成助手的 deny 项：级别 L4/L5，且该级的生效状态是 enforce，且不是只观察的规则。
// 到期时刻取规则自己的墙钟到期点，所以同一份规则每次合成的结果相同，不会因为取整抖动而被当成「变了」。
// 合计覆盖面按条目相加（重叠的会重复计，只会比助手按去重后算的多），超过助手的上限的条目不进内核，个数作为第二个返回值。
func fwDeny(in fwInputs) ([]fwhelper.Deny, int) {
	var picked []defrules.Entry
	for _, e := range in.Entries {
		if e.Level != defrules.LevelTemp && e.Level != defrules.LevelLong {
			continue
		}
		if in.Cfg.effective(int(e.Level)) != DefenseEnforce || e.Reason&defrules.ReasonObserve != 0 {
			continue
		}
		if !in.Now.Before(e.Deadline) || !e.Prefix.IsValid() {
			continue
		}
		picked = append(picked, e)
	}
	// 超过上限时留到期最晚的；同到期时刻按前缀排，保证结果稳定。
	sort.Slice(picked, func(i, j int) bool {
		if !picked[i].Deadline.Equal(picked[j].Deadline) {
			return picked[i].Deadline.After(picked[j].Deadline)
		}
		return picked[i].Prefix.Addr().Less(picked[j].Prefix.Addr())
	})
	if len(picked) > fwhelper.MaxDeny {
		picked = picked[:fwhelper.MaxDeny]
	}
	out := make([]fwhelper.Deny, 0, len(picked))
	var cover4, cover6 uint64
	overCover := 0
	for _, e := range picked {
		p := e.Prefix.Masked()
		v4, v6 := fwhelper.DenyCover(p)
		if cover4+v4 > fwhelper.MaxDenyCover4 || cover6+v6 > fwhelper.MaxDenyCover6 {
			overCover++
			continue
		}
		cover4, cover6 = cover4+v4, cover6+v6
		out = append(out, fwhelper.Deny{Prefix: p.String(), ExpiresUnix: e.Deadline.Unix()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Prefix != out[j].Prefix {
			return out[i].Prefix < out[j].Prefix
		}
		return out[i].ExpiresUnix < out[j].ExpiresUnix
	})
	return out, overCover
}

// Package route 是 pdnd 的分流引擎。
//
// 以前分流有两份实现：sing-box 那条把面板下发的匹配器原样透传给它自己解析，
// xray 那条逐字段翻译成 protobuf。同一条规则在两个内核上的行为由各自的上游
// 决定，我们既没有统一的语义，也没法测 —— 加一种匹配器要改两处，改漏一处的
// 表现是「节点换了内核之后分流悄悄失效」，而日志里什么都看不到。
//
// 这里把它收成一份：规则语义由这个包定义，匹配结果只取决于这里的代码。
//
// 规则求值的顺序语义：**从上到下，第一条命中即返回**。这与 sing-box 和 xray
// 一致，也是运营的直觉 —— 把特例写在前面、兜底写在后面。
package route

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/aegispanel/nodeagent/internal/confnum"
	"github.com/aegispanel/nodeagent/sniff"
)

// Meta 是一条待分流的连接的特征。
//
// Domain 与 IP 可能只有其一：客户端发来的目标可能是域名（还没解析），
// 也可能直接是 IP。两者都有时（域名已被解析）两类规则都能命中。
type Meta struct {
	Domain     string
	IP         netip.Addr
	Port       uint16
	SourceIP   netip.Addr
	SourcePort uint16
	Network    string // tcp / udp
	// Protocol 是入站协议名（如 vless、mieru），protocol 匹配器读它。
	Protocol string
	// AppProtocol 是嗅探出的应用层协议（tls / http / quic / bittorrent，见 sniff 包），没嗅探或没认出为空。
	AppProtocol string
	// UserID 是发起这条连接的账号（面板下发的整数用户号）；0 表示账号未知（回落、握手拨号、没有账号的入站）。
	// 路由规则不读它，只供访问留证（access 包）在数据面入口记账用。
	UserID int64
	// ChainCode 是入口链式成员编号：账号用的是成员别名凭据时 > 0，只供 chain_code 匹配器选落地出站；0 表示普通账号。
	ChainCode int
	// ResolveIP 是 IP 类条件（ip_cidr，以及规则集里的网段条目，如 geoip 展开出来的）遇到域名目标时的按需解析：
	// 一次 Match 里最多调一次，只在按顺序比到第一个要看 IP 的条件、目标又只有域名时才调，任一地址命中即算命中
	// （拦截照此从严；命中的规则把流量放到哪个出站，直连就只连满足它的那部分地址，见 Engine.Route 的 Resolution）；
	// 解析失败返回空，这些条件不命中、接着往下比。nil 时域名目标不比 IP 类规则。数据面（kernel）注入：会话自己的
	// goroutine 里阻塞解析，SS 共用的读循环里只查缓存。
	ResolveIP func(host string) []netip.Addr
}

// Rule 是一条编译好的规则。
//
// 编译期把正则、CIDR、端口都解析成可直接比较的形式。每条连接都要过一遍规则
// 表，在这里省下的解析开销是按连接数放大的 —— 一个万人节点每秒几千条连接，
// 每条都重新编译正则是不可接受的。
type Rule struct {
	OutboundTag string
	// Audit 是面板下发的审计编号（routes[].audit），0 表示不审计，见 audit.go。
	Audit int64

	domains          map[string]bool // 精确匹配
	suffixes         suffixSet       // 后缀集合（index.go），条数多时查找次数只与域名标签数有关
	keywords         []string
	regexps          []*regexp.Regexp
	cidrs            *ipSet // 网段区间表（index.go），二分查找
	ports            map[uint16]bool
	portRanges       []portRange
	sourceCIDRs      *ipSet
	sourcePorts      map[uint16]bool
	sourcePortRanges []portRange
	networks         map[string]bool
	protos           map[string]bool
	chainCodes       map[int]bool // 入口链式成员编号（面板下发的 chain_code）
	ruleSets         []*RuleSet   // rule_set 匹配器引用的规则集，命中任一即可

	// empty 表示这条规则没有任何条件，无条件命中。
	// 面板用它表达兜底出口。
	empty bool

	// 嗅探相关的两个字段放在最后，不挪动 match 热路径上前面字段的位置。
	appProtos map[string]bool // 嗅探出的应用层协议（app_protocol）
	// sniffProbe 是补上嗅探信息之后的判定（newSniffProbe）；结果不取决于嗅探的规则为 nil。
	sniffProbe *sniffProbe
}

type portRange struct {
	min uint16
	max uint16
}

// Engine 是编译后的规则表。
type Engine struct {
	rules []Rule
	// sniffable 是编译期算好的：有没有哪条规则的结果可能取决于嗅探（app_protocol 条件、域名类条件、
	// 含域名条目的规则集）。没有时 NeedsSniff 不过规则表，直接答不要。
	sniffable bool
	// final 是所有规则都没命中时的去向。
	final string
	// hasAudit 表示有规则带审计编号；没有时 MatchAudit 就是 Match。
	hasAudit bool
	// matchesIP：有规则要看目标 IP（ip_cidr，或引用的规则集里有网段条目）。没有时域名目标永远用不到
	// Meta.ResolveIP，数据面就不必装（ResolvesDomains）。
	matchesIP bool
}

// ResolvesDomains 报告这张表在目标只有域名时会不会用到 Meta.ResolveIP（有 IP 类条件）。数据面据此决定
// 装不装按需解析：不装就不为每次匹配多构造一个闭包。
func (e *Engine) ResolvesDomains() bool { return e.matchesIP }

// CompileStrict 是运行时用的编译：最终出站、规则指向的出站、rule_set 引用的规则集
// 任一不存在都整表拒绝，免得一次坏下发悄悄变成直出。sets 是配置文档 rule_sets 里
// 名字到已编译规则集的映射，没有规则集时可为 nil。
//
// geoip / geosite 由面板展开成规则集下发（节点不带库），规则里只剩 rule_set 引用。
func CompileStrict(rules []RawRule, outbounds map[string]bool, final string, sets map[string]*RuleSet) (*Engine, error) {
	if final == "" {
		return nil, fmt.Errorf("缺少最终出站")
	}
	if !outbounds[final] {
		return nil, fmt.Errorf("最终出站 %q 不存在", final)
	}
	e, _, err := compile(rules, outbounds, final, sets, true)
	return e, err
}

func compile(rules []RawRule, outbounds map[string]bool, final string, sets map[string]*RuleSet, strict bool) (*Engine, []string, error) {
	e := &Engine{final: final}
	var warnings []string

	for i, raw := range rules {
		r, err := compileOne(raw, sets)
		if err != nil {
			return nil, warnings, fmt.Errorf("第 %d 条规则: %w", i+1, err)
		}
		if !outbounds[r.OutboundTag] {
			if strict {
				return nil, warnings, fmt.Errorf("第 %d 条规则指向不存在的出站 %q", i+1, r.OutboundTag)
			}
			// 指向不存在的出站。跳过而不是报错：面板可能正在分两步下发
			// （先规则后出站），整表拒绝会让节点在中间态彻底没有分流。
			warnings = append(warnings,
				fmt.Sprintf("第 %d 条规则指向不存在的出站 %q，已跳过", i+1, r.OutboundTag))
			continue
		}
		r.sniffProbe = r.newSniffProbe()
		e.sniffable = e.sniffable || r.sniffProbe != nil
		e.rules = append(e.rules, r)
		e.hasAudit = e.hasAudit || r.Audit > 0
		e.matchesIP = e.matchesIP || r.cidrs != nil || slices.ContainsFunc(r.ruleSets, func(rs *RuleSet) bool { return rs.cidrs != nil })
	}
	return e, warnings, nil
}

// RawRule 是面板下发的原始规则。
type RawRule struct {
	Matcher     map[string]any
	OutboundTag string
	// Audit 是审计编号，0 表示不审计；负数整表拒绝。
	Audit int64
}

func compileOne(raw RawRule, sets map[string]*RuleSet) (Rule, error) {
	r := Rule{OutboundTag: raw.OutboundTag, Audit: raw.Audit}
	if r.OutboundTag == "" {
		return r, fmt.Errorf("缺少出站标签")
	}
	if r.Audit < 0 {
		return r, fmt.Errorf("审计编号 %d 无效", r.Audit)
	}
	if len(raw.Matcher) == 0 {
		r.empty = true
		return r, nil
	}

	var suffixes []string
	var cidrs, sourceCIDRs []netip.Prefix
	for key, val := range raw.Matcher {
		list, err := toStrings(val)
		if err != nil {
			return r, fmt.Errorf("匹配器 %q: %w", key, err)
		}
		if len(list) == 0 {
			return r, fmt.Errorf("匹配器 %q 至少需要一个有效值", key)
		}
		switch key {
		case "domain", "domains":
			if r.domains == nil {
				r.domains = make(map[string]bool, len(list))
			}
			for _, s := range list {
				r.domains[strings.ToLower(strings.TrimRight(s, "."))] = true
			}
		case "domain_suffix", "domain_suffixes":
			for _, s := range list {
				// 统一成不带前导点与尾点的形式。面板上两种写法都有人用，
				// 不归一化的话 ".example.com" 和 "example.com" 会是两条不同的规则。
				suffixes = append(suffixes, strings.ToLower(strings.TrimRight(strings.TrimPrefix(s, "."), ".")))
			}
		case "domain_keyword", "domain_keywords":
			for _, s := range list {
				r.keywords = append(r.keywords, strings.ToLower(s))
			}
		case "domain_regex", "domain_regexes":
			for _, s := range list {
				re, err := regexp.Compile(s)
				if err != nil {
					return r, fmt.Errorf("正则 %q 无效: %w", s, err)
				}
				r.regexps = append(r.regexps, re)
			}
		case "ip", "ip_cidr", "ip_cidrs":
			for _, s := range list {
				p, err := parseCIDR(s)
				if err != nil {
					return r, err
				}
				cidrs = append(cidrs, p)
			}
		case "rule_set", "rule_sets":
			for _, name := range list {
				rs := sets[name]
				if rs == nil {
					return r, fmt.Errorf("引用的规则集 %q 不存在", name)
				}
				r.ruleSets = append(r.ruleSets, rs)
			}
		case "port", "ports":
			if err := addPorts(list, &r.ports, &r.portRanges); err != nil {
				return r, err
			}
		case "source", "source_ip_cidr", "source_cidrs":
			for _, s := range list {
				p, err := parseCIDR(s)
				if err != nil {
					return r, fmt.Errorf("来源 %w", err)
				}
				sourceCIDRs = append(sourceCIDRs, p)
			}
		case "source_port", "source_ports":
			if err := addPorts(list, &r.sourcePorts, &r.sourcePortRanges); err != nil {
				return r, fmt.Errorf("来源%w", err)
			}
		case "network", "networks":
			if r.networks == nil {
				r.networks = make(map[string]bool, len(list))
			}
			for _, s := range list {
				r.networks[strings.ToLower(s)] = true
			}
		case "chain_code", "chain_codes":
			if r.chainCodes == nil {
				r.chainCodes = make(map[int]bool, len(list))
			}
			for _, s := range list {
				n, err := strconv.Atoi(s)
				if err != nil || n <= 0 {
					return r, fmt.Errorf("chain_code %q 必须是正整数", s)
				}
				r.chainCodes[n] = true
			}
		case "app_protocol":
			if r.appProtos == nil {
				r.appProtos = make(map[string]bool, len(list))
			}
			for _, s := range list {
				v := strings.ToLower(s)
				// 取值以嗅探器认得的为准（sniff.Known），与面板 appProtocols 同一组
				if !sniff.Known(v) {
					return r, fmt.Errorf("app_protocol 不认识 %q（只收 tls、http、quic、bittorrent）", s)
				}
				r.appProtos[v] = true
			}
		case "protocol", "protocols":
			if r.protos == nil {
				r.protos = make(map[string]bool, len(list))
			}
			for _, s := range list {
				r.protos[strings.ToLower(s)] = true
			}
		default:
			return r, fmt.Errorf("不认识的匹配器 %q", key)
		}
	}
	r.suffixes = newSuffixSet(suffixes)
	r.cidrs = newIPSet(cidrs)
	r.sourceCIDRs = newIPSet(sourceCIDRs)
	return r, nil
}

// parseCIDR 同时接受带掩码和不带掩码的写法。
//
// 面板上「封掉这个 IP」写成 1.2.3.4 是最自然的，要求必须写 /32 只会
// 制造错误。单个地址补成 /32 或 /128。
func parseCIDR(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("CIDR %q 无效: %w", s, err)
		}
		// Masked 把 192.168.1.5/24 归一成 192.168.1.0/24。
		// 不归一的话 netip 的 Contains 仍然工作，但两条等价规则
		// 在日志和去重时看起来不同。
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("IP %q 无效: %w", s, err)
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func addPorts(list []string, exact *map[uint16]bool, ranges *[]portRange) error {
	for _, s := range list {
		s = strings.TrimSpace(s)
		if lo, hi, ok := strings.Cut(s, "-"); ok {
			a, err1 := strconv.ParseUint(strings.TrimSpace(lo), 10, 16)
			b, err2 := strconv.ParseUint(strings.TrimSpace(hi), 10, 16)
			if err1 != nil || err2 != nil || a > b {
				return fmt.Errorf("端口区间 %q 无效", s)
			}
			*ranges = append(*ranges, portRange{min: uint16(a), max: uint16(b)})
			continue
		}
		v, err := strconv.ParseUint(s, 10, 16)
		if err != nil {
			return fmt.Errorf("端口 %q 无效", s)
		}
		if *exact == nil {
			*exact = make(map[uint16]bool)
		}
		(*exact)[uint16(v)] = true
	}
	return nil
}

// Match 返回这条连接该走的出站标签。
//
// 一条规则内部的多个条件是**与**关系（域名和端口都得对上），
// 同一条件的多个取值是**或**关系（列表里任一命中即可）。
// 这与 sing-box 和 xray 的语义一致。
func (e *Engine) Match(m Meta) string {
	domain := e.target(&m)
	ips := targetIPs{domain: domain, resolve: m.ResolveIP} // 不取 &m：取了 m 就逃逸到堆上，每次 Match 多一次分配
	if i := e.first(&m, domain, &ips); i >= 0 {
		return e.rules[i].OutboundTag
	}
	return e.final
}

// Resolution 是一次匹配为只有域名的目标做过的按需解析（Meta.ResolveIP）。数据面把它带到拨号与发包：路由按哪些
// 地址判的，直连就只连这些，不再查第二次 DNS（第二次可能答出别的地址，绕过刚比过的 IP 类规则）。
//
// Done 为假表示这次匹配没解析（目标是 IP、没装 ResolveIP、或比到 IP 类条件之前就命中了），出站照常自己解析。
type Resolution struct {
	Done bool
	// All 是解析出的全部地址；解析失败为空（这时直连也连不了，不再另查一次）。
	All []netip.Addr
	// Use 是直连能连的地址：命中的规则靠解析出的地址满足了 IP 类条件（ip_cidr、规则集的网段条目）时，是同时满足
	// 它各 IP 类条件的那部分；命中的规则不看 IP（域名、端口等）或没命中走兜底时同 All。可能为空（规则自己的
	// ip_cidr 与规则集网段各由不同的地址满足），这时直连失败。
	Use []netip.Addr
}

// Route 同 MatchAudit，另报告这次匹配为域名目标做过的解析（Resolution）。Match、MatchAudit 不经过它：用不到
// 解析结果的调用方（诊断、目标用不到按需解析的数据面）不付构造它的开销。
func (e *Engine) Route(m Meta) (string, int64, Resolution) {
	domain := e.target(&m)
	ips := targetIPs{domain: domain, resolve: m.ResolveIP}
	i := e.first(&m, domain, &ips)
	tag, audit, matched := e.final, int64(0), (*Rule)(nil)
	if i >= 0 {
		tag, audit, matched = e.rules[i].OutboundTag, e.rules[i].Audit, &e.rules[i]
	}
	if !ips.known {
		return tag, audit, Resolution{}
	}
	return tag, audit, ips.resolution(matched, domain)
}

// first 按顺序比，返回第一条命中的规则的下标，都不中返回 -1。
func (e *Engine) first(m *Meta, domain string, ips *targetIPs) int {
	for i := range e.rules {
		if e.rules[i].match(m, domain, ips) {
			return i
		}
	}
	return -1
}

// target 规范化 m 的目标，返回比域名类条件用的域名（小写、去结尾点）。目标 IP 带 zone（::1%lo、fe80::1%eth0，协议把
// 带 zone 的字面量解析成了地址）时去掉 zone 再比：ipSet 对带 zone 的地址一律不命中（同 netip.Prefix.Contains），不去掉
// 的话写成 ::1%lo 就绕过「::1/128 → 拦截」，拨号照样连到 ::1。zone 只选网卡、地址不变，所以按地址判；拨号仍用原目标，
// 不在这里拒绝。「域名」字段里写的 IP 字面量在 targetIPs.lookup 里认（比到 IP 类条件时才认，域名目标的热路径不多开销）。
func (e *Engine) target(m *Meta) string {
	if m.IP.Is6() && m.IP.Zone() != "" { // Is6 先挡掉 IPv4：Zone() 要解一次 unique 句柄
		m.IP = m.IP.WithZone("")
	}
	if m.SourceIP.Is6() && m.SourceIP.Zone() != "" {
		m.SourceIP = m.SourceIP.WithZone("")
	}
	return strings.ToLower(strings.TrimRight(m.Domain, "."))
}

// literalIP 认「域名」字段里写的 IP 字面量（可能带方括号与 zone，如 [::1%lo]），返回去掉 zone 的地址。先粗筛（带方括号
// 或冒号是 IPv6，以数字结尾是 IPv4：真域名的顶级域不是纯数字），普通域名不调 netip.ParseAddr：它的错误值要装箱，多一次分配。
func literalIP(domain string) (netip.Addr, bool) {
	if domain == "" {
		return netip.Addr{}, false
	}
	if last := domain[len(domain)-1]; domain[0] != '[' && strings.IndexByte(domain, ':') < 0 && (last < '0' || last > '9') {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(domain, "["), "]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.WithZone(""), true
}

// targetIPs 是一次 Match 里只有域名的目标给 IP 类规则比的地址：第一次用到才经 Meta.ResolveIP 解析，
// 同一次 Match 里后面的 IP 类规则复用结果。目标本身是 IP 时用不到它（Rule.match 直接比 Meta.IP）。
type targetIPs struct {
	domain   string
	resolve  func(host string) []netip.Addr
	resolved bool // 已经取过地址（lookup）
	// assumeHit 只给 NeedsSniff 的「可能命中」用：不解析，当作解析出的地址落在任何网段里（见 NeedsSniff）。
	assumeHit bool
	known     bool // 取到了：域名是 IP 字面量，或经 resolve 解析过（失败也算，addrs 为空）
	addrs     []netip.Addr
}

// lookup 第一次用到时取地址：没有 resolve 时为空（同改前，域名目标不比 IP 类规则；数据面在表里有 IP 类条件时总会装）；
// 「域名」是 IP 字面量（[::1]、127.0.0.1、::1%lo）就是它自己、不解析，否则写进域名字段就绕过 IP 段规则；其余经
// resolve 解析。
func (t *targetIPs) lookup() {
	if t.resolved {
		return
	}
	t.resolved = true
	if t.domain == "" {
		return
	}
	// IP 字面量（[::1]、127.0.0.1、::ffff:127.0.0.1、::1%lo）直接识别，不依赖 DNS 解析器：
	// 即使未提供 ResolveIP，把 IP 写进 Domain 字段也不能绕过 ip_cidr 规则。
	if ip, ok := literalIP(t.domain); ok {
		if t.resolve != nil {
			t.known = true
		}
		t.addrs = []netip.Addr{ip}
		return
	}
	if t.resolve == nil {
		return
	}
	t.known = true
	resolved := t.resolve(t.domain)
	hasZone := false
	for _, a := range resolved {
		if a.Is6() && a.Zone() != "" {
			hasZone = true
			break
		}
	}
	if !hasZone {
		t.addrs = resolved
		return
	}
	cleaned := make([]netip.Addr, len(resolved))
	for i, a := range resolved {
		if a.Is6() && a.Zone() != "" {
			a = a.WithZone("")
		}
		cleaned[i] = a
	}
	t.addrs = cleaned
}

// resolution 是这次匹配的解析结果（调用方已确认 known）；matched 是命中的规则，走兜底时为 nil。
func (t *targetIPs) resolution(matched *Rule, domain string) Resolution {
	res := Resolution{Done: true, All: t.addrs, Use: t.addrs}
	if matched == nil {
		return res
	}
	// 规则集靠域名类条目就满足了，不限地址；否则要地址落在某个规则集的网段里。
	needSets := len(matched.ruleSets) > 0
	for _, rs := range matched.ruleSets {
		if rs.match(domain, netip.Addr{}) {
			needSets = false
			break
		}
	}
	if matched.cidrs == nil && !needSets {
		return res
	}
	res.Use = nil
	for _, a := range t.addrs {
		if matched.cidrs != nil && !matched.cidrs.contains(a) {
			continue
		}
		if needSets && !slices.ContainsFunc(matched.ruleSets, func(rs *RuleSet) bool { return rs.cidrs != nil && rs.cidrs.contains(a) }) {
			continue
		}
		res.Use = append(res.Use, a)
	}
	return res
}

// matchResolved 是目标只有域名时网段（规则自己的 ip_cidr，或规则集里的网段条目）的比法：任一解析出的地址落在
// set 里即算命中。
func (t *targetIPs) matchResolved(set *ipSet) bool {
	if t.assumeHit {
		return true
	}
	t.lookup()
	for _, a := range t.addrs {
		if set.contains(a) {
			return true
		}
	}
	return false
}

// NeedsSniff 报告这条连接值不值得先嗅探再选出站：按规则顺序，第一条「补上嗅探信息才可能命中」的规则出现在
// 任何一条已经命中的规则之前才要。走向已经确定的连接不嗅探（嗅探会推迟建上游）；已经嗅探过的不再嗅探。
// 已经命中的规则补上嗅探信息也不会变：客户端给了域名就不用嗅出的覆盖，没有域名时域名类条件本来就不中。
func (e *Engine) NeedsSniff(m Meta) bool {
	if !e.sniffable || m.AppProtocol != "" {
		return false
	}
	domain := e.target(&m)
	// 判要不要嗅探不查 DNS（#126 的按需解析只在真正分流时做）。两边都偏向多嗅探：「已经命中」按不解析判（只有域名的目标
	// 不比 IP 类条件），「补上嗅探信息才可能命中」按解析出的地址都算命中判（couldMatch 的 assumeHit）。偏错了只是多嗅探
	// 一次，嗅探后的分流照样解析、照样拦；反过来漏嗅探，app_protocol 规则就永远不中。
	plain := targetIPs{domain: domain}
	for i := range e.rules {
		r := &e.rules[i]
		if r.match(&m, domain, &plain) {
			return false
		}
		if r.sniffProbe != nil && r.sniffProbe.couldMatch(&m, domain) {
			return true
		}
	}
	return false
}

// newSniffProbe 给结果可能取决于嗅探的规则（app_protocol 条件、域名类条件、含域名条目的规则集）生成判定用的副本，
// 其余规则返回 nil。副本把 app_protocol 记成「嗅出的是其中之一」，把域名类条件与含域名的规则集去掉，
// 只在目标没有域名时用（见 couldMatch）。在编译期做一次，Match 的热路径不为嗅探多做事。
func (r *Rule) newSniffProbe() *sniffProbe {
	domainDep := r.hasDomainCond() || r.ruleSetsHaveDomains()
	if r.appProtos == nil && !domainDep {
		return nil
	}
	p := &sniffProbe{needApp: r.appProtos != nil, withDomain: *r, withoutDomain: *r}
	// 每个传输层记一个这条规则要、又能在那个传输层上嗅出的协议：取哪一个都行，判定时当作嗅出的就是它
	for v := range r.appProtos {
		switch sniff.Transport(v) {
		case "tcp":
			p.appTCP = v
		case "udp":
			p.appUDP = v
		}
	}
	w := &p.withoutDomain
	w.domains, w.suffixes, w.keywords, w.regexps = nil, suffixSet{}, nil, nil
	if r.ruleSetsHaveDomains() {
		w.ruleSets = nil // 含域名的规则集嗅出域名后可能命中：当作不设限
	}
	return p
}

// sniffProbe 是一条规则补上嗅探信息之后的判定（newSniffProbe）。
type sniffProbe struct {
	needApp bool // 规则有 app_protocol 条件
	// appTCP、appUDP 是规则要的协议里能在 TCP 流、UDP 包上嗅出的一个；为空表示那个传输层上嗅不出规则要的任何协议。
	appTCP, appUDP string
	withDomain     Rule // 目标已有域名：只有 app_protocol 待定
	withoutDomain  Rule // 目标没有域名：域名类条件与含域名的规则集也待定
}

// couldMatch 报告补上嗅探信息后这条规则还可能命中（规则本身已判过不中）。
func (p *sniffProbe) couldMatch(m *Meta, domain string) bool {
	var app string
	switch strings.ToLower(m.Network) {
	case "tcp":
		app = p.appTCP
	case "udp":
		app = p.appUDP
	}
	// app 为空（这个传输层上嗅不出规则要的协议，如 TCP 上的 quic）时，规则的 app_protocol 条件判不中
	probe := *m
	probe.AppProtocol = app
	ips := targetIPs{domain: domain, assumeHit: true}
	if domain != "" {
		return p.needApp && p.withDomain.match(&probe, domain, &ips)
	}
	return p.withoutDomain.match(&probe, "", &ips)
}

// match 收 *Meta：Meta 有一百多字节，按值传每条规则都要拷一份，规则表长、全不中时（domain-miss）测得出来。
func (r *Rule) match(m *Meta, domain string, ips *targetIPs) bool {
	if r.empty {
		return true
	}
	if r.networks != nil && !r.networks[strings.ToLower(m.Network)] {
		return false
	}
	if r.protos != nil && !r.protos[strings.ToLower(m.Protocol)] {
		return false
	}
	if r.chainCodes != nil && !r.chainCodes[m.ChainCode] {
		return false
	}
	if r.ports != nil || len(r.portRanges) > 0 {
		if !matchPort(m.Port, r.ports, r.portRanges) {
			return false
		}
	}
	if r.sourcePorts != nil || len(r.sourcePortRanges) > 0 {
		if !matchPort(m.SourcePort, r.sourcePorts, r.sourcePortRanges) {
			return false
		}
	}
	if r.hasDomainCond() {
		if domain == "" || !r.matchDomain(domain) {
			return false
		}
	}
	if r.cidrs != nil {
		if m.IP.IsValid() {
			if !r.cidrs.contains(m.IP) {
				return false
			}
		} else if !ips.matchResolved(r.cidrs) {
			return false
		}
	}
	if r.sourceCIDRs != nil {
		if !m.SourceIP.IsValid() || !r.sourceCIDRs.contains(m.SourceIP) {
			return false
		}
	}
	if len(r.ruleSets) > 0 && !r.matchRuleSets(domain, m.IP, ips) {
		return false
	}
	if r.appProtos != nil && !r.appProtos[m.AppProtocol] {
		return false
	}
	return true
}

func (r *Rule) ruleSetsHaveDomains() bool {
	for _, rs := range r.ruleSets {
		if rs.hasDomains() {
			return true
		}
	}
	return false
}

// matchRuleSets：命中引用的任一规则集即可（同一条件多个取值是或关系）。目标只有域名、各规则集的域名类条目都
// 没命中时，再按需解析（ips，与 ip_cidr 共用同一次解析）比各规则集的网段条目：geoip 展开出来的网段与手写的
// ip_cidr 同一个口径。先比完域名类条目再解析，域名分类命中的连接不查 DNS。
func (r *Rule) matchRuleSets(domain string, ip netip.Addr, ips *targetIPs) bool {
	for _, rs := range r.ruleSets {
		if rs.match(domain, ip) {
			return true
		}
	}
	if ip.IsValid() {
		return false
	}
	for _, rs := range r.ruleSets {
		if rs.cidrs != nil && ips.matchResolved(rs.cidrs) {
			return true
		}
	}
	return false
}

func (r *Rule) hasDomainCond() bool {
	return len(r.domains) > 0 || len(r.suffixes.small) > 0 || r.suffixes.big != nil ||
		len(r.keywords) > 0 || len(r.regexps) > 0
}

func matchPort(p uint16, exact map[uint16]bool, ranges []portRange) bool {
	if exact[p] {
		return true
	}
	for _, current := range ranges {
		if p >= current.min && p <= current.max {
			return true
		}
	}
	return false
}

func (r *Rule) matchDomain(d string) bool {
	if r.domains[d] {
		return true
	}
	// 后缀必须落在标签边界上：suffix "example.com" 应当命中
	// "a.example.com" 和 "example.com" 本身，但不能命中
	// "notexample.com" —— 那是两个完全不同的域名。小表逐个比较（循环留在这里，见 suffixSet），大表查 map。
	for _, s := range r.suffixes.small {
		if d == s || (len(d) > len(s) && strings.HasSuffix(d, s) &&
			d[len(d)-len(s)-1] == '.') {
			return true
		}
	}
	if r.suffixes.big != nil && r.suffixes.matchBig(d) {
		return true
	}
	for _, k := range r.keywords {
		if strings.Contains(d, k) {
			return true
		}
	}
	for _, re := range r.regexps {
		if re.MatchString(d) {
			return true
		}
	}
	return false
}

// toStrings 把面板下发的 JSON 值归一成字符串切片。
//
// 同一个字段面板可能给单值也可能给数组（"port": 443 和 "port": [443, 8443]），
// 数字还会以 json.Number（gRPC 下发，UseNumber 解码）或 float64（本地缓存读回）到达。都在这里吃掉，
// 规则编译那边只面对 []string。
func toStrings(v any) ([]string, error) {
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) == "" {
			return nil, fmt.Errorf("值不能为空")
		}
		return []string{strings.TrimSpace(x)}, nil
	case float64, json.Number, int:
		n, ok := confnum.Int64(x)
		if !ok {
			return nil, fmt.Errorf("数值 %v 必须是整数", x)
		}
		return []string{strconv.FormatInt(n, 10)}, nil
	case []string:
		out := make([]string, 0, len(x))
		for _, e := range x {
			e = strings.TrimSpace(e)
			if e == "" {
				return nil, fmt.Errorf("列表不能包含空值")
			}
			out = append(out, e)
		}
		return out, nil
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			values, err := toStrings(e)
			if err != nil {
				return nil, err
			}
			out = append(out, values...)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("不支持的值类型 %T", v)
	}
}

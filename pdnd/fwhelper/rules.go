// Package fwhelper 是节点的内核层防御助手（docs/node-defense/DESIGN.md 第 79 行，ADR-001）：
// 节点主进程不拿 CAP_NET_ADMIN，只把「服务端口、never-block、deny 前缀、端口扫描参数」写成固定格式的规则文件；
// root 侧的助手（pandora-native defense-apply，由 systemd path / timer 单元触发）校验后生成 nft 脚本，一次事务替换表 pandora_defense。
//
// 规则文件不是 nft 语法：助手只认下面这个固定的 JSON 结构，数值与前缀全部经过解析再由助手自己格式化，
// 文件里的任何字符串都不会原样进入 nft 脚本。
package fwhelper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"sort"
	"time"
)

const (
	// Version 是规则文件的格式版本；助手不认识的版本一律拒绝。
	Version = 1
	// TableName 是助手独占的 nft 表（inet 族），助手只动这一张表。
	TableName = "pandora_defense"

	MaxFileBytes   = 16 << 20
	MaxServedPorts = 4096
	MaxNeverBlock  = 8192
	MaxDeny        = 200_000
	// maxDenyElements 是规整（嵌套前缀拆开）之后允许写进内核的元素总数。
	maxDenyElements = 400_000

	minBits4 = 8  // IPv4 前缀不宽于 /8：一条 0.0.0.0/0 不能把全世界封掉
	minBits6 = 16 // IPv6 前缀不宽于 /16

	maxDenyTTL = 30 * 24 * time.Hour

	// MaxDenyCover4 / MaxDenyCover6 是 deny 合计能覆盖多大的地址空间：各取全部可路由空间的 1/16。
	// IPv4 是 2^28 个地址（16 个 /8）；IPv6 按 /64 计（来源键的粒度），2^57 个 /64（512 个 /16，2000::/3 的 1/16）。
	// 单条前缀已有宽度下限，但几百条 /8 就能把全网封掉；这是给面板出错或被控时兜底的硬上限，
	// 正常的规则（显式规则不宽于 /16、「国内机房」策略只含云厂商网段）远到不了。
	MaxDenyCover4 uint64 = 1 << 28
	MaxDenyCover6 uint64 = 1 << 57
)

// DenyCover 返回一条 deny 前缀覆盖的地址量：IPv4 按地址数，IPv6 按 /64 个数（比 /64 窄的算 1 个）。
// 前缀不宽于 /8、/16（见 parsePrefix），所以结果不会溢出 uint64。
func DenyCover(p netip.Prefix) (v4, v6 uint64) {
	if p.Addr().Is4() {
		return 1 << uint(32-p.Bits()), 0 //nolint:gosec // Bits 在 [0, 32]
	}
	if p.Bits() >= 64 {
		return 0, 1
	}
	return 0, 1 << uint(64-p.Bits()) //nolint:gosec // Bits 在 [0, 64)
}

// Rules 是规则文件的内容。
type Rules struct {
	Version int `json:"version"`
	// Seq 由节点单调递增，只用于状态回报与排障。
	Seq uint64 `json:"seq"`
	// Enabled 为 false 时助手把整张表删掉（节点关掉内核层）。
	Enabled bool `json:"enabled"`
	// ServedPorts 是节点自己监听的 TCP 端口。deny 只丢打到这些端口的新连接（本机的 ssh 等别的服务不受影响）；
	// 端口扫描判定另用「这些端口并上本机所有处于监听状态的 TCP 端口」（见 ListeningTCPPorts）作为「有人在服务」的集合。
	ServedPorts []int `json:"served_ports"`
	Scan        Scan  `json:"scan"`
	// NeverBlock 是内核里先放行的前缀（面板、探针、管理员出口、已认证来源的豁免等）。
	NeverBlock []string `json:"never_block"`
	// Deny 是内核丢弃集合：带剩余有效期的前缀。只丢新连接的 SYN，已建立的连接不动。
	Deny []Deny `json:"deny"`
}

// Scan 是端口扫描判定参数：对没有监听的端口的 SYN，按来源地址限速，超过就标记。只标记、不丢：
// 判定只看 SYN 的源地址、没有握手校验，能伪造源地址的人可以把任意来源标成扫描器；标记只作为 syn_scan 信号交给
// 节点进程内的来源守卫（只限未认证的连接，认证过的来源不受影响）。
type Scan struct {
	Enabled    bool `json:"enabled"`
	FastRate   int  `json:"fast_rate"`    // 每秒
	FastBurst  int  `json:"fast_burst"`   // 个
	SlowPerMin int  `json:"slow_per_min"` // 每分钟
	SlowBurst  int  `json:"slow_burst"`   // 个
	TTLSec     int  `json:"ttl_sec"`      // 标记保留多久
}

// Deny 是一条丢弃前缀。到期时刻写绝对的 Unix 秒而不是剩余秒数：助手每次重新应用（本机监听端口变了、表被删了）都按「到期时刻减现在」
// 重算剩余时间，规则不会因为被重新应用而活得更久。已经到期的条目助手直接跳过；超过 30 天的按 30 天算。
type Deny struct {
	Prefix      string `json:"prefix"`
	ExpiresUnix int64  `json:"expires_unix"`
}

// DefaultScan 是 ADR-001 的第一版参数。
func DefaultScan() Scan {
	return Scan{Enabled: true, FastRate: 10, FastBurst: 20, SlowPerMin: 20, SlowBurst: 20, TTLSec: 600}
}

// DenyElem 是规整后的一条丢弃元素。
type DenyElem struct {
	Prefix netip.Prefix
	TTL    time.Duration
}

// Compiled 是校验与规整后的规则，渲染只认它。
type Compiled struct {
	Seq     uint64
	Enabled bool
	Scan    Scan
	// Node 是规则文件里节点自己的服务端口，deny 只作用于它们；Served 由助手在应用时再并上本机监听端口，只给扫描判定用。
	Node   []uint16
	Served []uint16
	Never4 []netip.Prefix
	Never6 []netip.Prefix
	Deny4  []DenyElem
	Deny6  []DenyElem
}

// ErrBadRules 表示规则文件不合规；助手保留上一份内核规则不动。
var ErrBadRules = errors.New("fwhelper: 规则文件不合规")

func bad(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadRules, fmt.Sprintf(format, args...))
}

// Parse 严格解析规则文件：大小上限、不认识的字段拒绝、后面不许跟多余内容。
func Parse(data []byte) (*Rules, error) {
	if len(data) > MaxFileBytes {
		return nil, bad("大小 %d 超过 %d", len(data), MaxFileBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Rules
	if err := dec.Decode(&r); err != nil {
		return nil, bad("JSON：%v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, bad("JSON 后面还有多余内容")
	}
	return &r, nil
}

// Compile 校验并规整；now 用来把 deny 的到期时刻换算成剩余时间。校验失败返回 ErrBadRules，不产生任何部分结果。
func (r *Rules) Compile(now time.Time) (*Compiled, error) {
	if r.Version != Version {
		return nil, bad("版本 %d 不认识（只认 %d）", r.Version, Version)
	}
	c := &Compiled{Seq: r.Seq, Enabled: r.Enabled, Scan: r.Scan}
	if !r.Enabled {
		return c, nil
	}
	if len(r.ServedPorts) > MaxServedPorts || len(r.NeverBlock) > MaxNeverBlock || len(r.Deny) > MaxDeny {
		return nil, bad("条目数超过上限（端口 %d、never-block %d、deny %d）", len(r.ServedPorts), len(r.NeverBlock), len(r.Deny))
	}
	ports := map[uint16]bool{}
	for _, p := range r.ServedPorts {
		if p < 1 || p > 65535 {
			return nil, bad("端口 %d 越界", p)
		}
		ports[uint16(p)] = true
	}
	for p := range ports {
		c.Node = append(c.Node, p)
	}
	sort.Slice(c.Node, func(i, j int) bool { return c.Node[i] < c.Node[j] })
	c.Served = append([]uint16(nil), c.Node...)
	if err := r.Scan.check(); err != nil {
		return nil, err
	}
	if r.Scan.Enabled && len(c.Served) == 0 {
		// 服务端口集合为空时每个 SYN 都算「打到没监听的端口」，会把所有人标成扫描器。
		return nil, bad("开了端口扫描判定但没有服务端口")
	}
	var never []netip.Prefix
	for _, s := range r.NeverBlock {
		p, err := parsePrefix(s, true)
		if err != nil {
			return nil, bad("never_block %q：%v", s, err)
		}
		never = append(never, p)
	}
	c.Never4, c.Never6 = splitFamily(mergePrefixes(never))
	var deny []DenyElem
	for _, d := range r.Deny {
		p, err := parsePrefix(d.Prefix, false)
		if err != nil {
			return nil, bad("deny %q：%v", d.Prefix, err)
		}
		if d.ExpiresUnix < 1 {
			return nil, bad("deny %q 缺少 expires_unix", d.Prefix)
		}
		ttl := time.Unix(d.ExpiresUnix, 0).Sub(now).Truncate(time.Second)
		if ttl < time.Second {
			continue // 已经到期
		}
		deny = append(deny, DenyElem{Prefix: p, TTL: min(ttl, maxDenyTTL)})
	}
	disjoint, err := disjointDeny(deny)
	if err != nil {
		return nil, err
	}
	// 合计覆盖面：先比较再相加（全部 /16 合计正好 2^64，先加会回绕成 0）。比 /64 窄的碎片按所属 /64 去重，
	// 与节点（kernel/defense_fw.go 按原前缀累加，比 /64 窄的算 1）同口径：节点没超的，这里也不会超。
	var cover4, cover6 uint64
	narrow := map[netip.Prefix]struct{}{}
	for _, e := range disjoint {
		v4, v6 := DenyCover(e.Prefix)
		if e.Prefix.Addr().Is6() && e.Prefix.Bits() > 64 {
			slash64, _ := e.Prefix.Addr().Prefix(64)
			if _, seen := narrow[slash64]; seen {
				continue
			}
			narrow[slash64] = struct{}{}
		}
		if v4 > MaxDenyCover4-cover4 || v6 > MaxDenyCover6-cover6 {
			return nil, bad("deny 合计覆盖面超过上限（IPv4 上限 %d 个地址，IPv6 上限 %d 个 /64）", MaxDenyCover4, MaxDenyCover6)
		}
		cover4, cover6 = cover4+v4, cover6+v6
	}
	for _, e := range disjoint {
		if e.Prefix.Addr().Is4() {
			c.Deny4 = append(c.Deny4, e)
		} else {
			c.Deny6 = append(c.Deny6, e)
		}
	}
	return c, nil
}

func (s Scan) check() error {
	if !s.Enabled {
		return nil
	}
	switch {
	case s.FastRate < 1 || s.FastRate > 10000:
		return bad("scan.fast_rate=%d 不在 1..10000 之内", s.FastRate)
	case s.FastBurst < 1 || s.FastBurst > 10000:
		return bad("scan.fast_burst=%d 不在 1..10000 之内", s.FastBurst)
	case s.SlowPerMin < 1 || s.SlowPerMin > 100000:
		return bad("scan.slow_per_min=%d 不在 1..100000 之内", s.SlowPerMin)
	case s.SlowBurst < 1 || s.SlowBurst > 10000:
		return bad("scan.slow_burst=%d 不在 1..10000 之内", s.SlowBurst)
	case s.TTLSec < 60 || s.TTLSec > 86400:
		return bad("scan.ttl_sec=%d 不在 60..86400 之内", s.TTLSec)
	}
	return nil
}

// parsePrefix 要求规范写法：能解析（带区域的写法 netip 自己就拒绝）、不是 IPv4 映射的 IPv6、主机位为 0。
// 丢弃前缀另有宽度下限；放行前缀（wide 为真）不设下限：放得再宽也只会让内核少丢东西，而 IPv6 的唯一本地地址段 fc00::/7 本来就比下限宽。
func parsePrefix(s string, wide bool) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	a := p.Addr()
	switch {
	case a.Is4In6():
		return netip.Prefix{}, errors.New("不许用 IPv4 映射的 IPv6 写法")
	case p != p.Masked():
		return netip.Prefix{}, errors.New("主机位必须为 0")
	case wide:
	case a.Is4() && p.Bits() < minBits4:
		return netip.Prefix{}, fmt.Errorf("IPv4 前缀不得宽于 /%d", minBits4)
	case a.Is6() && p.Bits() < minBits6:
		return netip.Prefix{}, fmt.Errorf("IPv6 前缀不得宽于 /%d", minBits6)
	}
	return p, nil
}

func splitFamily(ps []netip.Prefix) (v4, v6 []netip.Prefix) {
	for _, p := range ps {
		if p.Addr().Is4() {
			v4 = append(v4, p)
		} else {
			v6 = append(v6, p)
		}
	}
	return v4, v6
}

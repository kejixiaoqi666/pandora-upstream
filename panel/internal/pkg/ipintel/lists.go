package ipintel

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"sort"
	"strings"
)

// 前缀名单（DEF-307）：Tor 出口、云厂商公布的地址段。它们和 ASN 表不同——只回答「这个地址在不在名单里」，
// 用来补 ASN 名字里看不出来的机房（云厂商把地址租给客户，AS 名可能是客户自己的），或标出 Tor 出口。
// 名单来自外部，所以和 ASN 表一样：严格解析（一行坏数据整份拒绝）、过宽的前缀拒绝（一条 0.0.0.0/0 就会把所有人判成机房）、
// 规模有下限、相对旧版缩水超限就保留旧版。

// ListLimits 是名单解析的上限。
type ListLimits struct {
	MaxEntries   int // 条目数上限
	MaxLineBytes int // 单行字节上限（文本名单）
}

// DefaultListLimits 对应 AWS（约 1.6 万条）与 Tor 出口（约 2 千条）的实测规模留数倍余量。
var DefaultListLimits = ListLimits{MaxEntries: 200_000, MaxLineBytes: 512}

// 名单里的前缀不能比这更宽：下面是 IPv4 /8、IPv6 /16，与规则包同一条线。
const (
	listMinBits4 = 8
	listMinBits6 = 16
)

func checkListPrefix(p netip.Prefix) (netip.Prefix, error) {
	a := p.Addr().Unmap().WithZone("")
	bits := p.Bits()
	if p.Addr().Is4In6() {
		bits -= 96
	}
	if bits < 0 {
		return netip.Prefix{}, fmt.Errorf("%w: 不合法的前缀 %s", ErrBadData, p)
	}
	q := netip.PrefixFrom(a, bits).Masked()
	if !q.IsValid() || a.Is4() && bits < listMinBits4 || a.Is6() && bits < listMinBits6 {
		return netip.Prefix{}, fmt.Errorf("%w: 前缀 %s 过宽或不合法", ErrBadData, p)
	}
	return q, nil
}

// ParsePrefixList 解析纯文本名单：每行一个地址或 CIDR，# 开头的行与空行跳过。任何一行不合法都整份拒绝。
func ParsePrefixList(r io.Reader, lim ListLimits) ([]netip.Prefix, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, min(4096, lim.MaxLineBytes)), lim.MaxLineBytes)
	var out []netip.Prefix
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if i := strings.IndexAny(line, " \t#"); i >= 0 {
			line = line[:i] // 允许行尾注释
		}
		var p netip.Prefix
		if strings.Contains(line, "/") {
			var err error
			if p, err = netip.ParsePrefix(line); err != nil {
				return nil, fmt.Errorf("%w: 不是合法的网段 %q", ErrBadData, line)
			}
		} else {
			a, err := netip.ParseAddr(line)
			if err != nil {
				return nil, fmt.Errorf("%w: 不是合法的地址 %q", ErrBadData, line)
			}
			a = a.Unmap()
			p = netip.PrefixFrom(a, a.BitLen())
		}
		q, err := checkListPrefix(p)
		if err != nil {
			return nil, err
		}
		if out = append(out, q); len(out) > lim.MaxEntries {
			return nil, fmt.Errorf("%w: 条目超过上限 %d", ErrBadData, lim.MaxEntries)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%w: 读取失败: %v", ErrBadData, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: 名单是空的", ErrBadData)
	}
	return out, nil
}

// ParseAWSRanges 解析 AWS 的 ip-ranges.json：prefixes[].ip_prefix 与 ipv6_prefixes[].ipv6_prefix。
func ParseAWSRanges(r io.Reader, lim ListLimits) ([]netip.Prefix, error) {
	var doc struct {
		Prefixes []struct {
			Prefix string `json:"ip_prefix"`
		} `json:"prefixes"`
		V6 []struct {
			Prefix string `json:"ipv6_prefix"`
		} `json:"ipv6_prefixes"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: 不是合法的 JSON: %v", ErrBadData, err)
	}
	raw := make([]string, 0, len(doc.Prefixes)+len(doc.V6))
	for _, p := range doc.Prefixes {
		raw = append(raw, p.Prefix)
	}
	for _, p := range doc.V6 {
		raw = append(raw, p.Prefix)
	}
	return parseCIDRs(raw, lim)
}

// ParseGCPRanges 解析 Google Cloud 的 cloud.json：prefixes[].ipv4Prefix 或 ipv6Prefix。
func ParseGCPRanges(r io.Reader, lim ListLimits) ([]netip.Prefix, error) {
	var doc struct {
		Prefixes []struct {
			V4 string `json:"ipv4Prefix"`
			V6 string `json:"ipv6Prefix"`
		} `json:"prefixes"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: 不是合法的 JSON: %v", ErrBadData, err)
	}
	raw := make([]string, 0, len(doc.Prefixes))
	for _, p := range doc.Prefixes {
		switch {
		case p.V4 != "":
			raw = append(raw, p.V4)
		case p.V6 != "":
			raw = append(raw, p.V6)
		default:
			return nil, fmt.Errorf("%w: 有一条既没有 ipv4Prefix 也没有 ipv6Prefix", ErrBadData)
		}
	}
	return parseCIDRs(raw, lim)
}

func parseCIDRs(raw []string, lim ListLimits) ([]netip.Prefix, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: 名单是空的", ErrBadData)
	}
	if len(raw) > lim.MaxEntries {
		return nil, fmt.Errorf("%w: 条目超过上限 %d", ErrBadData, lim.MaxEntries)
	}
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("%w: 不是合法的网段 %q", ErrBadData, s)
		}
		q, err := checkListPrefix(p)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

// PrefixSet 是不可变的前缀集合：合并成升序、互不重叠的区间，查询是二分。
type PrefixSet struct{ v4, v6 []run }

// NewPrefixSet 把前缀合并成集合。
func NewPrefixSet(ps []netip.Prefix) *PrefixSet {
	v4, v6 := excludeRuns(ps)
	return &PrefixSet{v4: v4, v6: v6}
}

// Contains 报告地址是否在集合里。nil 集合什么都不包含。
func (s *PrefixSet) Contains(a netip.Addr) bool {
	if s == nil {
		return false
	}
	a = a.Unmap().WithZone("")
	var key u128
	runs := s.v6
	if a.Is4() {
		b := a.As4()
		key = u128{0, uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])}
		runs = s.v4
	} else if a.Is6() {
		b := a.As16()
		for i := 0; i < 8; i++ {
			key.hi = key.hi<<8 | uint64(b[i])
			key.lo = key.lo<<8 | uint64(b[8+i])
		}
	} else {
		return false
	}
	i := sort.Search(len(runs), func(i int) bool { return key.less(runs[i].s) }) // 第一个起点在 key 之后的区间
	return i > 0 && !runs[i-1].e.less(key)
}

// Stats 返回集合规模：区间数（Rows4 / Rows6）与 v4 覆盖的地址数。
func (s *PrefixSet) Stats() Stats {
	st := Stats{Rows4: len(s.v4), Rows6: len(s.v6)}
	for _, r := range s.v4 {
		st.Addrs4 += r.e.lo - r.s.lo + 1
	}
	return st
}

// Prefixes 把集合展开成最简 CIDR（升序、v4 在前）。nil 集合返回空。
func (s *PrefixSet) Prefixes() []netip.Prefix {
	if s == nil {
		return nil
	}
	var out []netip.Prefix
	emit := func(p netip.Prefix) { out = append(out, p) }
	for _, r := range s.v4 {
		cidrs4(r.s.lo, r.e.lo, emit)
	}
	for _, r := range s.v6 {
		cidrs6(r.s, r.e, emit)
	}
	return out
}

// Encode 把集合写成规范文本（每行一个最简 CIDR，升序、v4 在前），ParsePrefixList 能读回同一个集合。
func (s *PrefixSet) Encode() []byte {
	var b strings.Builder
	emit := func(p netip.Prefix) { b.WriteString(p.String()); b.WriteByte('\n') }
	for _, r := range s.v4 {
		cidrs4(r.s.lo, r.e.lo, emit)
	}
	for _, r := range s.v6 {
		cidrs6(r.s, r.e, emit)
	}
	return []byte(b.String())
}

// CheckListReplace 判断名单能否用 next 替换 prev：区间数低于 minRows 是残缺数据；相对旧版区间数缩水超过 maxShrink 保留旧版。
// prev 为空（第一次）只看下限。增长不限制。
func CheckListReplace(prev, next Stats, minRows int, maxShrink float64) error {
	rows := next.Rows4 + next.Rows6
	if rows < minRows {
		return fmt.Errorf("%w: 名单规模过小 %d 条（下限 %d）", ErrBadData, rows, minRows)
	}
	was := prev.Rows4 + prev.Rows6
	if was > 0 && float64(rows) < float64(was)*(1-maxShrink) {
		return fmt.Errorf("%w: 相对旧名单缩水超过 %.0f%%（%d→%d）", ErrBadData, maxShrink*100, was, rows)
	}
	return nil
}

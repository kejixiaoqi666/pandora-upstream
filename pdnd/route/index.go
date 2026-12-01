package route

import (
	"cmp"
	"encoding/binary"
	"net/netip"
	"slices"
	"strings"
)

// 本文件是规则内部的索引结构：后缀集合与网段集合。
//
// 规则一大（单条规则可有上万个后缀或网段，如整份国家网段、域名分类），逐个比较
// 就成了每条连接都要付的线性成本。这里在编译期把值整理成可查的形式，
// 匹配时按域名的标签数或网段数的对数次查找，语义与逐个比较完全一致。

// suffixSet 是域名后缀集合，值是不带前导点的小写后缀。
//
// 条数少时逐个比较（几条后缀比查 map 快，线上常见的就是这种）；
// 超过 smallSuffixMax 条改查 map：从完整域名开始，每次去掉最左边一个标签再查一次，
// 次数等于域名的标签数（通常 2–5 次），与规则里有多少后缀无关。子串查 map 不分配内存。
type suffixSet struct {
	small []string
	big   map[string]struct{}
}

// smallSuffixMax 是逐个比较的上限，按基准测试取的分界（16 条左右两种做法耗时相当）。
const smallSuffixMax = 16

func newSuffixSet(list []string) *suffixSet {
	if len(list) == 0 {
		return nil
	}
	uniq := make(map[string]struct{}, len(list))
	for _, v := range list {
		uniq[v] = struct{}{}
	}
	if len(uniq) > smallSuffixMax {
		return &suffixSet{big: uniq}
	}
	small := make([]string, 0, len(uniq))
	for _, v := range list {
		if _, ok := uniq[v]; ok {
			small = append(small, v)
			delete(uniq, v)
		}
	}
	return &suffixSet{small: small}
}

func (s *suffixSet) match(d string) bool {
	if s.big == nil {
		for _, v := range s.small {
			// 后缀必须落在标签边界上。
			if d == v || (len(d) > len(v) && strings.HasSuffix(d, v) && d[len(d)-len(v)-1] == '.') {
				return true
			}
		}
		return false
	}
	for {
		if _, ok := s.big[d]; ok {
			return true
		}
		i := strings.IndexByte(d, '.')
		if i < 0 {
			return false
		}
		d = d[i+1:]
	}
}

// ipSet 是网段集合：编译期把网段换成闭区间，排序并合并重叠，
// 查找时二分。v4 与 v6 分开存，v4 用 32 位整数比较最快。
type ipSet struct {
	v4 []span4
	v6 []span6
}

type span4 struct{ lo, hi uint32 }

// u128 按大端拆成高低两半，比较时先高后低。
type u128 struct{ hi, lo uint64 }

type span6 struct{ lo, hi u128 }

func (a u128) cmp(b u128) int {
	if c := cmp.Compare(a.hi, b.hi); c != 0 {
		return c
	}
	return cmp.Compare(a.lo, b.lo)
}

// next 返回 a+1；全 1 时回绕成 0，调用方用 ok 区分。
func (a u128) next() (u128, bool) {
	lo := a.lo + 1
	hi := a.hi
	if lo == 0 {
		hi++
	}
	return u128{hi: hi, lo: lo}, !(lo == 0 && hi == 0)
}

func addr4(a netip.Addr) uint32 {
	b := a.As4()
	return binary.BigEndian.Uint32(b[:])
}

func addr6(a netip.Addr) u128 {
	b := a.As16()
	return u128{hi: binary.BigEndian.Uint64(b[:8]), lo: binary.BigEndian.Uint64(b[8:])}
}

// newIPSet 把网段列表整理成区间表；输入已由 parseCIDR 归一（Masked、v4 不带映射）。
func newIPSet(prefixes []netip.Prefix) *ipSet {
	if len(prefixes) == 0 {
		return nil
	}
	s := &ipSet{}
	for _, p := range prefixes {
		a := p.Addr()
		if a.Is4() {
			lo := addr4(a)
			hi := lo | ^uint32(0)>>uint(p.Bits())
			s.v4 = append(s.v4, span4{lo: lo, hi: hi})
			continue
		}
		lo := addr6(a)
		hi := lo
		bits := p.Bits()
		// 移位量达到位宽时 Go 得 0，/64、/128 不用特判。
		switch {
		case bits <= 64:
			hi.hi |= ^uint64(0) >> uint(bits)
			hi.lo = ^uint64(0)
		default:
			hi.lo |= ^uint64(0) >> uint(bits-64)
		}
		s.v6 = append(s.v6, span6{lo: lo, hi: hi})
	}
	s.v4 = merge4(s.v4)
	s.v6 = merge6(s.v6)
	return s
}

func merge4(in []span4) []span4 {
	if len(in) == 0 {
		return nil
	}
	slices.SortFunc(in, func(a, b span4) int { return cmp.Compare(a.lo, b.lo) })
	out := in[:1]
	for _, c := range in[1:] {
		last := &out[len(out)-1]
		// 相邻也合并（last.hi+1 == c.lo）；last.hi 为全 1 时已覆盖到底。
		if last.hi == ^uint32(0) || c.lo <= last.hi+1 {
			if c.hi > last.hi {
				last.hi = c.hi
			}
			continue
		}
		out = append(out, c)
	}
	return slices.Clip(out)
}

func merge6(in []span6) []span6 {
	if len(in) == 0 {
		return nil
	}
	slices.SortFunc(in, func(a, b span6) int { return a.lo.cmp(b.lo) })
	out := in[:1]
	for _, c := range in[1:] {
		last := &out[len(out)-1]
		n, ok := last.hi.next()
		if !ok || c.lo.cmp(n) <= 0 {
			if c.hi.cmp(last.hi) > 0 {
				last.hi = c.hi
			}
			continue
		}
		out = append(out, c)
	}
	return slices.Clip(out)
}

// contains 判断地址是否落在任一网段内；v4 映射的 v6 地址按 v4 查。
func (s *ipSet) contains(ip netip.Addr) bool {
	// 先还原 v4 映射地址（Unmap 去掉 zone），再按 netip.Prefix.Contains 的口径让带 zone 的地址不命中，
	// 次序与改前的逐个比较一致：带 zone 的 v4 映射地址按 v4 命中。
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	if ip.Zone() != "" {
		return false
	}
	if ip.Is4() {
		x := addr4(ip)
		v := s.v4
		// 找第一个 lo > x 的区间，它前一个是唯一可能包含 x 的区间。
		i, j := 0, len(v)
		for i < j {
			h := int(uint(i+j) >> 1)
			if v[h].lo <= x {
				i = h + 1
			} else {
				j = h
			}
		}
		return i > 0 && x <= v[i-1].hi
	}
	if !ip.Is6() {
		return false
	}
	x := addr6(ip)
	v := s.v6
	i, j := 0, len(v)
	for i < j {
		h := int(uint(i+j) >> 1)
		if v[h].lo.cmp(x) <= 0 {
			i = h + 1
		} else {
			j = h
		}
	}
	return i > 0 && x.cmp(v[i-1].hi) <= 0
}

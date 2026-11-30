package defrules

import (
	"net/netip"
	"sort"
	"time"
)

// Entry 是装进匹配表的一条规则：到期时刻用本机单调时钟（time.Time 带单调读数）。
type Entry struct {
	ID       uint64
	Level    uint8
	Prefix   netip.Prefix
	Reason   uint16
	Deadline time.Time
}

type key6 struct{ hi, lo uint64 }

// Set 是不可变的匹配表：按前缀长度分层的精确匹配（每层一个哈希表，键是掩码后的地址），
// 查询时从最长的前缀往短的找，命中第一条没过期的就返回；没有堆分配。层数就是表里出现过的不同前缀长度，通常个位数。
type Set struct {
	v4     []layer4
	v6     []layer6
	nrules int
}

type layer4 struct {
	bits int
	m    map[uint32]slot
}

type layer6 struct {
	bits int
	m    map[key6]slot
}

type slot struct {
	id       uint64
	level    uint8
	reason   uint16
	deadline time.Time
}

// Compile 把规则编成匹配表。同一前缀有多条时留到期最晚的（级别高的优先于到期，避免短 TTL 的 L5 被长 TTL 的 L4 盖掉）。
func Compile(entries []Entry) *Set {
	s := &Set{}
	l4 := map[int]map[uint32]slot{}
	l6 := map[int]map[key6]slot{}
	for _, e := range entries {
		p := e.Prefix.Masked()
		sl := slot{id: e.ID, level: e.Level, reason: e.Reason, deadline: e.Deadline}
		if p.Addr().Is4() {
			m := l4[p.Bits()]
			if m == nil {
				m = map[uint32]slot{}
				l4[p.Bits()] = m
			}
			k := key4(p.Addr())
			if old, ok := m[k]; !ok || better(sl, old) {
				m[k] = sl
			}
		} else {
			m := l6[p.Bits()]
			if m == nil {
				m = map[key6]slot{}
				l6[p.Bits()] = m
			}
			k := keyOf6(p.Addr())
			if old, ok := m[k]; !ok || better(sl, old) {
				m[k] = sl
			}
		}
	}
	for bits, m := range l4 {
		s.v4 = append(s.v4, layer4{bits: bits, m: m})
		s.nrules += len(m)
	}
	for bits, m := range l6 {
		s.v6 = append(s.v6, layer6{bits: bits, m: m})
		s.nrules += len(m)
	}
	sort.Slice(s.v4, func(i, j int) bool { return s.v4[i].bits > s.v4[j].bits })
	sort.Slice(s.v6, func(i, j int) bool { return s.v6[i].bits > s.v6[j].bits })
	return s
}

func better(a, b slot) bool {
	if a.level != b.level {
		return a.level > b.level
	}
	return a.deadline.After(b.deadline)
}

// Len 是表里的前缀条数（同前缀合并后）。
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	return s.nrules
}

// Match 是一次命中的结果。
type Match struct {
	ID     uint64
	Level  uint8
	Reason uint16
}

// Lookup 查地址是否被一条没过期的规则覆盖。IPv4 映射的 IPv6 地址按 IPv4 查；zone 忽略。s 为 nil 返回未命中。
// 没有堆分配。
func (s *Set) Lookup(a netip.Addr, now time.Time) (Match, bool) {
	if s == nil || !a.IsValid() {
		return Match{}, false
	}
	a = a.Unmap()
	if a.Is4() {
		k := key4(a)
		for i := range s.v4 {
			l := &s.v4[i]
			if sl, ok := l.m[mask4(k, l.bits)]; ok && now.Before(sl.deadline) {
				return Match{ID: sl.id, Level: sl.level, Reason: sl.reason}, true
			}
		}
		return Match{}, false
	}
	k := keyOf6(a)
	for i := range s.v6 {
		l := &s.v6[i]
		if sl, ok := l.m[mask6(k, l.bits)]; ok && now.Before(sl.deadline) {
			return Match{ID: sl.id, Level: sl.level, Reason: sl.reason}, true
		}
	}
	return Match{}, false
}

func key4(a netip.Addr) uint32 {
	b := a.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func mask4(k uint32, bits int) uint32 {
	if bits == 0 {
		return 0
	}
	return k &^ (1<<(32-bits) - 1)
}

func keyOf6(a netip.Addr) key6 {
	b := a.As16()
	var k key6
	for i := 0; i < 8; i++ {
		k.hi = k.hi<<8 | uint64(b[i])
		k.lo = k.lo<<8 | uint64(b[8+i])
	}
	return k
}

func mask6(k key6, bits int) key6 {
	switch {
	case bits == 0:
		return key6{}
	case bits < 64:
		return key6{hi: k.hi &^ (1<<(64-bits) - 1)}
	case bits == 64:
		return key6{hi: k.hi}
	case bits < 128:
		return key6{hi: k.hi, lo: k.lo &^ (1<<(128-bits) - 1)}
	default:
		return k
	}
}

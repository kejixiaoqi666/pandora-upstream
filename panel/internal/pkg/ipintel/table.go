// Package ipintel 是 IP 情报的纯计算部分：把「起止地址 → ASN、国家、AS 名」的公开数据解析成不可变的查询表，
// 做数据校验与骤降守卫。不碰网络与数据库（拉取、落库、定时在 node 模块），所以能被表驱动测试逐行钉死。
//
// 数据源选型（DEF-301，2026-10-30 实测，见 docs/node-defense/RESEARCH.md）：iptoasn 的 ip2asn-combined
// （公有领域，约每小时更新，v4+v6 一个文件，带国家与 AS 名）。RouteViews pfx2as 滞后约两天、没有名字、v6 另放，
// 只当备选。解析器只认「起 止 ASN 国家 名」五列制表符分隔格式，换源只需换解析函数。
//
// 不变量：
//   - 表一经构建不可变，查询无锁，可在任意多个 goroutine 里并发读；整表替换靠上层 atomic 指针。
//   - 区间互不重叠、按起点有序；解析时发现重叠整份拒绝（数据有问题就别用）。
//   - AS0（未路由）的行不进表：查不到就是「没有信息」，不猜。
package ipintel

import (
	"net/netip"
	"sort"
)

// Info 是一次查询的结果。
type Info struct {
	ASN     uint32
	Country string // ISO 3166-1 两位大写；源里是 None / 空则为空串
	Name    string // AS 名（源里的描述，原样）
}

type v4Range struct {
	start, end uint32
	asn        uint32
	meta       uint32 // names 的下标
}

type v6Range struct {
	startHi, startLo uint64
	endHi, endLo     uint64
	asn              uint32
	meta             uint32
}

// meta 把「国家 + 名」去重存一份，区间只存下标。
type meta struct {
	country string
	name    string
}

// Stats 是一张表的规模，给骤降守卫与状态页用。
type Stats struct {
	Rows4     int    // v4 区间数
	Rows6     int    // v6 区间数
	ASNs      int    // 不同 ASN 数
	Addrs4    uint64 // v4 覆盖的地址总数
	Malformed int    // 解析时丢弃的坏行数
}

// Table 是不可变的 ASN 查询表。
type Table struct {
	v4    []v4Range
	v6    []v6Range
	metas []meta
	stats Stats
}

// Stats 返回表的规模。
func (t *Table) Stats() Stats {
	if t == nil {
		return Stats{}
	}
	return t.stats
}

// Lookup 查一个地址；4in6 写法按 v4 查。没有记录（未路由、保留地址、表为空）返回 false。
func (t *Table) Lookup(a netip.Addr) (Info, bool) {
	if t == nil || !a.IsValid() {
		return Info{}, false
	}
	a = a.Unmap()
	if a.Is4() {
		b := a.As4()
		n := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		i := sort.Search(len(t.v4), func(i int) bool { return t.v4[i].start > n }) - 1
		if i < 0 || n > t.v4[i].end {
			return Info{}, false
		}
		return t.info(t.v4[i].asn, t.v4[i].meta), true
	}
	hi, lo := split6(a)
	i := sort.Search(len(t.v6), func(i int) bool {
		r := &t.v6[i]
		return r.startHi > hi || (r.startHi == hi && r.startLo > lo)
	}) - 1
	if i < 0 {
		return Info{}, false
	}
	r := &t.v6[i]
	if hi > r.endHi || (hi == r.endHi && lo > r.endLo) {
		return Info{}, false
	}
	return t.info(r.asn, r.meta), true
}

func (t *Table) info(asn, m uint32) Info {
	mt := t.metas[m]
	return Info{ASN: asn, Country: mt.country, Name: mt.name}
}

func split6(a netip.Addr) (hi, lo uint64) {
	b := a.As16()
	for i := 0; i < 8; i++ {
		hi = hi<<8 | uint64(b[i])
		lo = lo<<8 | uint64(b[8+i])
	}
	return hi, lo
}

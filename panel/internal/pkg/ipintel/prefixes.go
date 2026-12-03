package ipintel

import (
	"math/bits"
	"net/netip"
	"sort"
)

// Prefixes 把表里满足 match 的区间展开成最少的 CIDR 前缀：相邻且都满足的区间先合并，再把 exclude 里的地址整段切掉
// （切除而不是整条丢弃：一台自家服务器落在某家云的大网段里，只该让出它自己那一小段）。
// 结果按地址升序、v4 在前；总数超过 limit 时放弃并返回 complete=false（不返回半份：调用方拿到不完整的封禁集合比没有更糟）。
// 用于策略编译：「国内机房 ASN」展开成节点要执行的前缀。
func (t *Table) Prefixes(match func(Info) bool, exclude []netip.Prefix, limit int) (out []netip.Prefix, complete bool) {
	if t == nil || match == nil {
		return nil, true
	}
	verdict := make(map[[2]uint32]bool)
	hit := func(asn, m uint32) bool {
		k := [2]uint32{asn, m}
		v, ok := verdict[k]
		if !ok {
			v = match(t.info(asn, m))
			verdict[k] = v
		}
		return v
	}
	ex4, ex6 := excludeRuns(exclude)

	var runs4 []run
	for _, r := range t.v4 {
		if !hit(r.asn, r.meta) {
			continue
		}
		runs4 = appendRun(runs4, run{u128{0, uint64(r.start)}, u128{0, uint64(r.end)}})
	}
	var runs6 []run
	for _, r := range t.v6 {
		if !hit(r.asn, r.meta) {
			continue
		}
		runs6 = appendRun(runs6, run{u128{r.startHi, r.startLo}, u128{r.endHi, r.endLo}})
	}

	over := false
	emit := func(p netip.Prefix) {
		if len(out) >= limit {
			over = true
			return
		}
		out = append(out, p)
	}
	for _, r := range subtractRuns(runs4, ex4) {
		cidrs4(r.s.lo, r.e.lo, emit)
		if over {
			return nil, false
		}
	}
	for _, r := range subtractRuns(runs6, ex6) {
		cidrs6(r.s, r.e, emit)
		if over {
			return nil, false
		}
	}
	return out, true
}

// run 是闭区间 [s, e]。
type run struct{ s, e u128 }

// appendRun 追加一段；与上一段首尾相接就合并（输入按起点升序）。
func appendRun(runs []run, r run) []run {
	if n := len(runs); n > 0 && runs[n-1].e != maxU128 && runs[n-1].e.add1() == r.s {
		runs[n-1].e = r.e
		return runs
	}
	return append(runs, r)
}

// excludeRuns 把要排除的前缀按地址族拆成升序、互不重叠（相邻的也合并）的区间。
func excludeRuns(ps []netip.Prefix) (v4, v6 []run) {
	for _, p := range ps {
		if !p.IsValid() {
			continue
		}
		p = p.Masked()
		a := p.Addr()
		if a.Is4In6() {
			a = a.Unmap()
			p = netip.PrefixFrom(a, p.Bits()-96)
			if p.Bits() < 0 {
				continue
			}
		}
		if a.Is4() {
			b := a.As4()
			s := u128{0, uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])}
			v4 = append(v4, run{s, u128{0, s.lo | (1<<uint(32-p.Bits()) - 1)}}) //nolint:gosec // p.Bits() 在 [0, 32]
			continue
		}
		b := a.As16()
		var s u128
		for i := 0; i < 8; i++ {
			s.hi = s.hi<<8 | uint64(b[i])
			s.lo = s.lo<<8 | uint64(b[8+i])
		}
		v6 = append(v6, run{s, s.orHostBits(128 - p.Bits())})
	}
	return mergeRuns(v4), mergeRuns(v6)
}

func mergeRuns(rs []run) []run {
	sort.Slice(rs, func(i, j int) bool { return rs[i].s.less(rs[j].s) })
	var out []run
	for _, r := range rs {
		if n := len(out); n > 0 && (!out[n-1].e.less(r.s) || (out[n-1].e != maxU128 && out[n-1].e.add1() == r.s)) {
			if out[n-1].e.less(r.e) {
				out[n-1].e = r.e
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// subtractRuns 返回 runs 去掉 ex 之后剩下的区间。两者都升序，ex 互不重叠。
func subtractRuns(runs, ex []run) []run {
	if len(ex) == 0 {
		return runs
	}
	var out []run
	j := 0
	for _, r := range runs {
		cur, alive := r.s, true
		for j < len(ex) && ex[j].e.less(cur) {
			j++
		}
		for k := j; alive && k < len(ex) && !r.e.less(ex[k].s); k++ {
			x := ex[k]
			if cur.less(x.s) {
				out = append(out, run{cur, x.s.sub1()})
			}
			if !x.e.less(r.e) {
				alive = false
				break
			}
			cur = x.e.add1()
		}
		if alive {
			out = append(out, run{cur, r.e})
		}
	}
	return out
}

// cidrs4 把 [start, end]（含）展开成最少的对齐前缀。
func cidrs4(start, end uint64, emit func(netip.Prefix)) {
	for start <= end {
		size := uint64(1) << 32
		if start != 0 {
			size = start & -start
		}
		for size > end-start+1 {
			size >>= 1
		}
		b := [4]byte{byte(start >> 24), byte(start >> 16), byte(start >> 8), byte(start)} //nolint:gosec // G115：逐字节取 IPv4 地址的 4 个八位组，截断正是要的
		emit(netip.PrefixFrom(netip.AddrFrom4(b), 32-bits.TrailingZeros64(size)))
		start += size
	}
}

type u128 struct{ hi, lo uint64 }

var maxU128 = u128{^uint64(0), ^uint64(0)}

func (a u128) add1() u128 {
	a.lo++
	if a.lo == 0 {
		a.hi++
	}
	return a
}

func (a u128) sub1() u128 {
	if a.lo == 0 {
		a.hi--
	}
	a.lo--
	return a
}

func (a u128) less(b u128) bool { return a.hi < b.hi || (a.hi == b.hi && a.lo < b.lo) }

// sub 返回 a-b（要求 a >= b）。
func (a u128) sub(b u128) u128 {
	lo, borrow := bits.Sub64(a.lo, b.lo, 0)
	hi, _ := bits.Sub64(a.hi, b.hi, borrow)
	return u128{hi, lo}
}

// orHostBits 把低 n 位置 1。
func (a u128) orHostBits(n int) u128 {
	switch {
	case n <= 0:
	case n >= 128:
		return maxU128
	case n < 64:
		a.lo |= 1<<uint(n) - 1
	case n == 64:
		a.lo = ^uint64(0)
	default:
		a.lo = ^uint64(0)
		a.hi |= 1<<uint(n-64) - 1 //nolint:gosec // 这一支 n 在 (64, 128)
	}
	return a
}

func (a u128) addPow2(k int) u128 {
	var lo, hi uint64
	var carry uint64
	if k < 64 {
		lo, carry = bits.Add64(a.lo, 1<<uint(k), 0) //nolint:gosec // 这一支 k 在 [0, 64)
		hi, _ = bits.Add64(a.hi, 0, carry)
	} else {
		lo = a.lo
		hi, _ = bits.Add64(a.hi, 1<<uint(k-64), 0) //nolint:gosec // 这一支 k 在 [64, 128)
	}
	return u128{hi, lo}
}

func (a u128) tz() int {
	if a.lo != 0 {
		return bits.TrailingZeros64(a.lo)
	}
	if a.hi != 0 {
		return 64 + bits.TrailingZeros64(a.hi)
	}
	return 128
}

// floorLog2 返回 ⌊log2(a)⌋（a > 0）。
func (a u128) floorLog2() int {
	if a.hi != 0 {
		return 64 + bits.Len64(a.hi) - 1
	}
	return bits.Len64(a.lo) - 1
}

func (a u128) addr() netip.Addr {
	var b [16]byte
	for i := 0; i < 8; i++ {
		b[i] = byte(a.hi >> (56 - 8*uint(i)))   //nolint:gosec // i 在 [0, 8)
		b[8+i] = byte(a.lo >> (56 - 8*uint(i))) //nolint:gosec // 同上
	}
	return netip.AddrFrom16(b)
}

// cidrs6 把 [start, end]（含）展开成最少的对齐前缀。
func cidrs6(start, end u128, emit func(netip.Prefix)) {
	for !end.less(start) {
		k := start.tz()
		if m := end.sub(start).floorLog2Plus1(); m < k {
			k = m
		}
		emit(netip.PrefixFrom(start.addr(), 128-k))
		next := start.addPow2(k)
		if k == 128 || next.less(start) || next == start {
			return
		}
		start = next
	}
}

// floorLog2Plus1 把 a 当作「区间长度减 1」，返回长度里最大的 2 的幂指数 ⌊log2(a+1)⌋；a 为全 1 时是 128。
func (a u128) floorLog2Plus1() int {
	if a == maxU128 {
		return 128
	}
	return a.add1().floorLog2()
}

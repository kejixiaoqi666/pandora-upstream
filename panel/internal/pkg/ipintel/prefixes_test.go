package ipintel

import (
	"math/rand"
	"net/netip"
	"strings"
	"testing"
)

func lastAddr4(p netip.Prefix) uint64 {
	b := p.Addr().As4()
	first := uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])
	return first + (uint64(1) << (32 - p.Bits())) - 1
}

func addr4(n uint64) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
}

func TestCidrs4CoverExactly(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	cases := [][2]uint64{{0, 0}, {0, 1<<32 - 1}, {1, 1<<32 - 1}, {0, 1<<32 - 2}, {5, 5}, {1, 2}, {3, 12}, {1<<32 - 1, 1<<32 - 1}}
	for i := 0; i < 3000; i++ {
		a, b := rng.Uint64()%(1<<32), rng.Uint64()%(1<<32)
		if i%3 == 0 { // 短区间更容易踩边
			b = a + rng.Uint64()%300
			if b > 1<<32-1 {
				b = 1<<32 - 1
			}
		}
		if a > b {
			a, b = b, a
		}
		cases = append(cases, [2]uint64{a, b})
	}
	for _, c := range cases {
		var got []netip.Prefix
		cidrs4(c[0], c[1], func(p netip.Prefix) { got = append(got, p) })
		next := c[0]
		for _, p := range got {
			if p != p.Masked() {
				t.Fatalf("%v: %s 不是对齐前缀", c, p)
			}
			if p.Addr() != addr4(next) {
				t.Fatalf("%v: %s 应从 %s 开始（有缺口或重叠）", c, p, addr4(next))
			}
			next = lastAddr4(p) + 1
		}
		if next != c[1]+1 {
			t.Fatalf("%v: 覆盖到 %d 就停了", c, next-1)
		}
		// 最少：相邻两条不能合并成更大的对齐前缀
		for i := 1; i < len(got); i++ {
			if got[i].Bits() == got[i-1].Bits() && got[i-1].Masked() == netip.PrefixFrom(got[i-1].Addr(), got[i-1].Bits()-1).Masked() {
				t.Fatalf("%v: %s 和 %s 本可以合并", c, got[i-1], got[i])
			}
		}
	}
	var one []netip.Prefix
	cidrs4(0, 1<<32-1, func(p netip.Prefix) { one = append(one, p) })
	if len(one) != 1 || one[0].String() != "0.0.0.0/0" {
		t.Fatalf("全空间应是 /0：%v", one)
	}
}

func TestCidrs6CoverExactly(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	type rg struct{ s, e u128 }
	cases := []rg{
		{u128{}, maxU128}, {u128{0, 1}, maxU128}, {u128{}, u128{^uint64(0), ^uint64(0) - 1}},
		{u128{0, ^uint64(0)}, u128{1, 0}}, {u128{0, 7}, u128{0, 7}}, {u128{1, 0}, u128{1, 0}},
		{u128{0x20010db8 << 32, 0}, u128{0x20010db8<<32 | 0xffffffff, ^uint64(0)}},
	}
	for i := 0; i < 3000; i++ {
		s := u128{rng.Uint64(), rng.Uint64()}
		if i%2 == 0 {
			s.hi &= 0x00000000ffffffff // 小一点的值，更容易碰到进位与对齐
		}
		e := s
		switch i % 3 {
		case 0:
			e = u128{s.hi, s.lo + rng.Uint64()%5000}
			if e.lo < s.lo {
				e.hi++
			}
		case 1:
			e = u128{s.hi + rng.Uint64()%4, rng.Uint64()}
			if e.less(s) {
				e = s
			}
		default:
			e = u128{rng.Uint64(), rng.Uint64()}
			if e.less(s) {
				s, e = e, s
			}
		}
		cases = append(cases, rg{s, e})
	}
	for _, c := range cases {
		var got []netip.Prefix
		cidrs6(c.s, c.e, func(p netip.Prefix) { got = append(got, p) })
		next := c.s
		done := false
		for _, p := range got {
			if done {
				t.Fatalf("%v: 覆盖完整之后还有多余前缀 %s", c, p)
			}
			if p != p.Masked() {
				t.Fatalf("%v: %s 不是对齐前缀", c, p)
			}
			if p.Addr() != next.addr() {
				t.Fatalf("%v: %s 应从 %s 开始", c, p, next.addr())
			}
			last := next.addPow2(128 - p.Bits()) // 下一个起点（最后一块会回绕到 0）
			if last.less(next) || last == next {
				done = true
				next = maxU128
				continue
			}
			next = last
		}
		if !done {
			if c.e.add1() != next {
				t.Fatalf("%v: 覆盖到 %v 就停了", c, next.addr())
			}
		} else if c.e != maxU128 {
			t.Fatalf("%v: 回绕了但区间没到地址空间末尾", c)
		}
	}
}

func rangesTable() *Table {
	data := strings.Join([]string{
		"1.0.0.0\t1.0.0.255\t4134\tCN\tCHINANET-BACKBONE",
		"1.0.1.0\t1.0.1.255\t45090\tCN\tTENCENT-NET",
		"1.0.2.0\t1.0.3.255\t37963\tCN\tALIBABA-CN-NET",
		"1.0.8.0\t1.0.8.255\t37963\tCN\tALIBABA-CN-NET",
		"2001:db8::\t2001:db8:0:ffff:ffff:ffff:ffff:ffff\t37963\tCN\tALIBABA-CN-NET",
		"2001:db9::\t2001:db9::ffff\t4134\tCN\tCHINANET-BACKBONE",
	}, "\n")
	tb, err := ParseIP2ASN(strings.NewReader(data), DefaultParseLimits)
	if err != nil {
		panic(err)
	}
	return tb
}

func TestTablePrefixes(t *testing.T) {
	tb := rangesTable()
	isCloud := func(i Info) bool { return i.ASN == 45090 || i.ASN == 37963 }
	got, ok := tb.Prefixes(isCloud, nil, 100)
	if !ok {
		t.Fatal("不该超限")
	}
	want := []string{"1.0.1.0/24", "1.0.2.0/23", "1.0.8.0/24", "2001:db8::/48"}
	if len(got) != 4 {
		t.Fatalf("%v", got)
	}
	// 1.0.1.0/24 与 1.0.2.0/23 相邻（1.0.1.255 → 1.0.2.0）会合并成 1.0.1.0-1.0.3.255 再展开：/24 + /23
	for i, w := range want {
		if got[i].String() != w {
			t.Fatalf("第 %d 条 %s，应为 %s（全部：%v）", i, got[i], w, got)
		}
	}
	if none, ok := tb.Prefixes(func(Info) bool { return false }, nil, 10); !ok || len(none) != 0 {
		t.Fatal("没有命中应得到空集")
	}
	if out, ok := tb.Prefixes(isCloud, nil, 3); ok || out != nil {
		t.Fatalf("超限必须放弃而不是返回半份：%v %v", out, ok)
	}
	if out, ok := tb.Prefixes(isCloud, nil, 4); !ok || len(out) != 4 {
		t.Fatalf("恰好等于上限不算超：%v %v", out, ok)
	}
	var nilT *Table
	if out, ok := nilT.Prefixes(isCloud, nil, 10); !ok || out != nil {
		t.Fatal("空表安全")
	}
	if out, ok := tb.Prefixes(nil, nil, 10); !ok || out != nil {
		t.Fatalf("没给匹配函数应得到空集而不是崩：%v %v", out, ok)
	}
}

func TestTablePrefixesMergesAcrossASNs(t *testing.T) {
	tb := rangesTable()
	all := func(i Info) bool { return i.ASN != 0 }
	got, _ := tb.Prefixes(all, nil, 100)
	// 1.0.0.0-1.0.3.255 四个相邻 /24 合并成 /22
	if got[0].String() != "1.0.0.0/22" {
		t.Fatalf("相邻区间应合并：%v", got)
	}
}

// 在 1.0.0.0/16（65536 个地址）里随机造区间与排除，逐地址对照：结果必须恰好等于「命中且不在排除里」的地址集合。
func TestPrefixesExcludeBitmapProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	const base = 1 << 24 // 1.0.0.0
	for iter := 0; iter < 200; iter++ {
		var lines []string
		want := make([]bool, 1<<16)
		pos := rng.Intn(300)
		for pos < 1<<16 {
			n := 1 + rng.Intn(4000)
			if pos+n > 1<<16 {
				n = 1<<16 - pos
			}
			asn := []int{45090, 37963, 4134}[rng.Intn(3)]
			name := map[int]string{45090: "TENCENT-NET", 37963: "ALIBABA-CN-NET", 4134: "CHINANET-BACKBONE"}[asn]
			lines = append(lines, addr4(uint64(base+pos)).String()+"\t"+addr4(uint64(base+pos+n-1)).String()+"\t"+itoa(asn)+"\tCN\t"+name)
			if asn != 4134 {
				for i := pos; i < pos+n; i++ {
					want[i] = true
				}
			}
			pos += n + rng.Intn(3000)
		}
		tb, err := ParseIP2ASN(strings.NewReader(strings.Join(lines, "\n")), DefaultParseLimits)
		if err != nil {
			t.Fatal(err)
		}
		var ex []netip.Prefix
		for i := rng.Intn(25); i > 0; i-- {
			bitsN := 16 + rng.Intn(17)
			a := addr4(uint64(base + rng.Intn(1<<16)))
			p := netip.PrefixFrom(a, bitsN).Masked()
			ex = append(ex, p)
			for off := 0; off < 1<<16; off++ {
				if p.Contains(addr4(uint64(base + off))) {
					want[off] = false
				}
			}
		}
		got, ok := tb.Prefixes(func(i Info) bool { return i.ASN != 4134 }, ex, 1_000_000)
		if !ok {
			t.Fatal("不该超限")
		}
		have := make([]bool, 1<<16)
		for _, p := range got {
			if p != p.Masked() {
				t.Fatalf("%s 不是对齐前缀", p)
			}
			first := int(p.Addr().As4()[2])<<8 | int(p.Addr().As4()[3])
			for i := 0; i < 1<<(32-p.Bits()); i++ {
				if have[first+i] {
					t.Fatalf("iter %d: %s 与前面的结果重叠", iter, p)
				}
				have[first+i] = true
			}
		}
		for i := range want {
			if want[i] != have[i] {
				t.Fatalf("iter %d: 地址 %s 应=%v 实=%v（排除 %v）", iter, addr4(uint64(base+i)), want[i], have[i], ex)
			}
		}
	}
}

func TestPrefixesExcludeEdges(t *testing.T) {
	tb := rangesTable()
	isCloud := func(i Info) bool { return i.ASN == 45090 || i.ASN == 37963 }
	pfx := func(ss ...string) []netip.Prefix {
		var out []netip.Prefix
		for _, s := range ss {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out
	}
	strs := func(ps []netip.Prefix) string {
		var s []string
		for _, p := range ps {
			s = append(s, p.String())
		}
		return strings.Join(s, " ")
	}
	cases := []struct{ name, ex, want string }{
		{"无排除", "", "1.0.1.0/24 1.0.2.0/23 1.0.8.0/24 2001:db8::/48"},
		{"单个地址切开", "1.0.2.5/32", "1.0.1.0/24 1.0.2.0/30 1.0.2.4/32 1.0.2.6/31 1.0.2.8/29 1.0.2.16/28 1.0.2.32/27 1.0.2.64/26 1.0.2.128/25 1.0.3.0/24 1.0.8.0/24 2001:db8::/48"},
		{"整段被覆盖", "1.0.8.0/24", "1.0.1.0/24 1.0.2.0/23 2001:db8::/48"},
		{"排除比命中更宽", "1.0.0.0/16", "2001:db8::/48"},
		{"跨两段命中", "1.0.1.128/25 1.0.2.0/25", "1.0.1.0/25 1.0.2.128/25 1.0.3.0/24 1.0.8.0/24 2001:db8::/48"},
		{"排除与命中不相交", "9.9.9.9/32 2001:dba::/32", "1.0.1.0/24 1.0.2.0/23 1.0.8.0/24 2001:db8::/48"},
		{"v6 排除掉前一半", "2001:db8::/49", "2001:db8:0:8000::/49 1.0.1.0/24"},
		{"v4 映射写法也生效", "::ffff:1.0.8.0/120", "1.0.1.0/24 1.0.2.0/23 2001:db8::/48"},
		{"重复与重叠的排除", "1.0.8.0/24 1.0.8.0/25 1.0.8.128/25", "1.0.1.0/24 1.0.2.0/23 2001:db8::/48"},
	}
	for _, c := range cases {
		var ex []netip.Prefix
		if c.ex != "" {
			ex = pfx(strings.Fields(c.ex)...)
		}
		got, ok := tb.Prefixes(isCloud, ex, 1000)
		if !ok {
			t.Fatalf("%s: 不该超限", c.name)
		}
		g := strs(got)
		if c.name == "v6 排除掉前一半" { // 只比较集合，不关心 v4 / v6 的相对顺序
			if !strings.Contains(g, "2001:db8:0:8000::/49") || strings.Contains(g, "2001:db8::/48") || strings.Count(g, "2001:") != 1 {
				t.Fatalf("%s: %s", c.name, g)
			}
			continue
		}
		if g != c.want {
			t.Fatalf("%s:\n 得 %s\n 应 %s", c.name, g, c.want)
		}
	}
	// 切除让条数变多，超限时同样放弃而不是返回半份
	if out, ok := tb.Prefixes(isCloud, pfx("1.0.2.5/32"), 5); ok || out != nil {
		t.Fatal("超限必须放弃")
	}
}

func TestSubtractRunsWrapEdges(t *testing.T) {
	all := []run{{u128{}, maxU128}}
	got := subtractRuns(all, []run{{u128{}, u128{0, 9}}, {u128{^uint64(0), ^uint64(0) - 4}, maxU128}})
	if len(got) != 1 || got[0].s != (u128{0, 10}) || got[0].e != (u128{^uint64(0), ^uint64(0) - 5}) {
		t.Fatalf("%+v", got)
	}
	if got := subtractRuns(all, []run{{u128{}, maxU128}}); len(got) != 0 {
		t.Fatalf("排除全空间应空：%+v", got)
	}
}

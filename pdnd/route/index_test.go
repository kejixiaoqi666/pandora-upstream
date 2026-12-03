package route

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"runtime"
	"strings"
	"testing"
)

// 逐个比较的参考实现：索引结构必须与它逐条结果一致。
func naiveSuffix(list []string, d string) bool {
	for _, s := range list {
		if d == s || (len(d) > len(s) && strings.HasSuffix(d, s) && d[len(d)-len(s)-1] == '.') {
			return true
		}
	}
	return false
}

func naiveIP(list []netip.Prefix, ip netip.Addr) bool {
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	for _, p := range list {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func TestSuffixSetMatchesNaive(t *testing.T) {
	list := []string{"example.com", "co.uk", "a.b.c.d", "", "x"}
	// 少量走逐个比较，补足到超过分界走 map，两种都要与参考一致。
	big := append([]string(nil), list...)
	for i := 0; len(big) <= smallSuffixMax; i++ {
		big = append(big, fmt.Sprintf("pad%d.invalid", i))
	}
	cases := []string{
		"example.com", "a.example.com", "notexample.com", "com", "example.co.uk",
		"co.uk", "uk", "b.c.d", "z.a.b.c.d", "x", "a.x", "ax", "a.", "a..b", ".", "",
	}
	for _, l := range [][]string{list, big} {
		// 经规则的匹配路径查（小表的循环在 matchDomain 里）。
		r := Rule{suffixes: newSuffixSet(l)}
		if (r.suffixes.big != nil) != (len(l) > smallSuffixMax) {
			t.Fatalf("%d 条后缀选错了结构", len(l))
		}
		for _, d := range cases {
			if got, want := r.matchDomain(d), naiveSuffix(l, d); got != want {
				t.Errorf("%d 条，域名 %q：索引 %v，逐个比较 %v", len(l), d, got, want)
			}
		}
	}
}

func TestIPSetMatchesNaive(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var list []netip.Prefix
	for _, s := range []string{"0.0.0.0/0", "::/0", "255.255.255.255/32", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff/128", "10.0.0.0/8", "10.1.0.0/16", "11.0.0.0/8", "2001:db8::/32", "2001:db8:1::/48", "::ffff:0:0/96"} {
		list = append(list, netip.MustParsePrefix(s).Masked())
	}
	// 随机网段：覆盖重叠、相邻、嵌套，以及 /0、/64、/128 等边界位数。
	for i := 0; i < 2000; i++ {
		var b [16]byte
		for k := range b {
			b[k] = byte(r.IntN(4)) // 取值集中，制造大量重叠
		}
		if i%2 == 0 {
			a := netip.AddrFrom4([4]byte(b[:4]))
			list = append(list, netip.PrefixFrom(a, r.IntN(33)).Masked())
		} else {
			a := netip.AddrFrom16(b)
			list = append(list, netip.PrefixFrom(a, r.IntN(129)).Masked())
		}
	}
	for n := 0; n < len(list); n += 97 {
		sub := list[n:min(len(list), n+300)]
		set := newIPSet(append([]netip.Prefix(nil), sub...))
		for i := 0; i < 3000; i++ {
			var b [16]byte
			for k := range b {
				b[k] = byte(r.IntN(4))
			}
			if i%5 == 0 {
				b[r.IntN(16)] = 0xff
			}
			var ip netip.Addr
			switch i % 3 {
			case 0:
				ip = netip.AddrFrom4([4]byte(b[:4]))
			case 1:
				ip = netip.AddrFrom16(b)
			default:
				ip = netip.AddrFrom16(netip.AddrFrom4([4]byte(b[:4])).As16()) // v4 映射
			}
			if got, want := set.contains(ip), naiveIP(sub, ip); got != want {
				t.Fatalf("地址 %s：索引 %v，逐个比较 %v", ip, got, want)
			}
		}
	}
	// 每个网段的两个端点与端点外侧一个地址：区间上下界算错一位、二分比较写成严格小于，
	// 随机地址几乎碰不到，端点一查就出来。/63、/64、/65、/127 是 v6 高低两半交界附近的位数。
	for _, s := range []string{"2001:db8:0:2::/63", "2001:db8:0:4::/64", "2001:db8:0:6:8000::/65", "2001:db8::a/127", "2001:db8::c/128", "192.0.2.4/31", "198.51.100.0/23", "203.0.113.128/25"} {
		list = append(list, netip.MustParsePrefix(s))
	}
	for n := 0; n < len(list); n += 97 {
		sub := list[n:min(len(list), n+300)]
		if n+300 < len(list) {
			sub = append(append([]netip.Prefix(nil), sub...), list[len(list)-8:]...)
		}
		set := newIPSet(append([]netip.Prefix(nil), sub...))
		for _, p := range sub {
			lo, hi := p.Masked().Addr(), lastAddr(p)
			probes := []netip.Addr{lo, hi, lo.Prev(), hi.Next()}
			if lo.Is4() {
				probes = append(probes, netip.AddrFrom16(lo.As16()), netip.AddrFrom16(hi.As16()))
			}
			for _, ip := range probes {
				if !ip.IsValid() {
					continue
				}
				if got, want := set.contains(ip), naiveIP(sub, ip); got != want {
					t.Fatalf("网段 %s 端点附近 %s：索引 %v，逐个比较 %v", p, ip, got, want)
				}
			}
		}
	}
	// 全 0、全 1 两端。
	set := newIPSet(list[:4])
	for _, s := range []string{"0.0.0.0", "255.255.255.255", "::", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"} {
		if !set.contains(netip.MustParseAddr(s)) {
			t.Errorf("%s 应命中", s)
		}
	}
	// zone：与改前的逐个比较一致，先把 v4 映射地址还原成 v4（zone 随之去掉）再比，纯 v6 带 zone 不命中任何网段。
	zoned := newIPSet([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fe80::/10")})
	for _, s := range []string{"fe80::1%eth0", "::ffff:10.0.0.1%eth0", "::ffff:11.0.0.1%eth0"} {
		ip := netip.MustParseAddr(s)
		if got, want := zoned.contains(ip), naiveIP([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fe80::/10")}, ip); got != want {
			t.Errorf("%s：索引 %v，逐个比较 %v", s, got, want)
		}
	}
}

// lastAddr 是网段里最后一个地址。
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// 内存上限：大规则集编译后的堆增量（验收 ≤30MB）。
func TestBigRuleSetMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("大规则集内存测量较慢")
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	e := bigEngine(t)
	runtime.GC()
	runtime.ReadMemStats(&after)
	mb := float64(after.HeapAlloc-before.HeapAlloc) / (1 << 20)
	t.Logf("10 万后缀 + 1 万网段，编译后堆增量 %.1f MB", mb)
	if mb > 30 {
		t.Fatalf("堆增量 %.1f MB 超过 30 MB", mb)
	}
	runtime.KeepAlive(e)
}

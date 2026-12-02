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
		set := newSuffixSet(l)
		if (set.big != nil) != (len(l) > smallSuffixMax) {
			t.Fatalf("%d 条后缀选错了结构", len(l))
		}
		for _, d := range cases {
			if got, want := set.match(d), naiveSuffix(l, d); got != want {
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
	// 全 0、全 1 两端。
	set := newIPSet(list[:4])
	for _, s := range []string{"0.0.0.0", "255.255.255.255", "::", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"} {
		if !set.contains(netip.MustParseAddr(s)) {
			t.Errorf("%s 应命中", s)
		}
	}
	if set.contains(netip.MustParseAddr("fe80::1%eth0")) {
		t.Error("带 zone 的地址不应命中（与 netip.Prefix.Contains 一致）")
	}
}

// 大规则集：10 万条后缀 + 1 万条网段，放在同一条规则里。
func bigEngine(tb testing.TB) *Engine {
	tb.Helper()
	r := rand.New(rand.NewPCG(3, 4))
	sfx := make([]any, 0, 100000)
	for i := 0; i < 100000; i++ {
		sfx = append(sfx, fmt.Sprintf("s%d.example%d.com", i, i%977))
	}
	cidrs := make([]any, 0, 10000)
	for i := 0; i < 9000; i++ {
		cidrs = append(cidrs, fmt.Sprintf("%d.%d.%d.0/24", 1+r.IntN(220), r.IntN(256), r.IntN(256)))
	}
	for i := 0; i < 1000; i++ {
		cidrs = append(cidrs, fmt.Sprintf("2001:db8:%x:%x::/64", r.IntN(65536), r.IntN(65536)))
	}
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"domain_suffix": sfx}, OutboundTag: "proxy"},
		{Matcher: map[string]any{"ip": cidrs}, OutboundTag: "proxy"},
	}, map[string]bool{"proxy": true, "direct": true}, "direct", nil)
	if err != nil {
		tb.Fatal(err)
	}
	return e
}

func BenchmarkMatchBigRuleSet(b *testing.B) {
	e := bigEngine(b)
	metas := []Meta{
		{Domain: "www.s777.example777.com", Port: 443, Network: "tcp"},       // 后缀命中
		{Domain: "cdn.static.unrelated-site.org", Port: 443, Network: "tcp"}, // 后缀不中、无 IP 走兜底
		{IP: netip.MustParseAddr("203.0.113.9"), Port: 443, Network: "tcp"},
		{IP: netip.MustParseAddr("2001:db8::1"), Port: 443, Network: "udp"},
	}
	for i, m := range metas {
		b.Run([]string{"suffix-hit", "suffix-miss", "v4", "v6"}[i], func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = e.Match(m)
			}
		})
	}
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

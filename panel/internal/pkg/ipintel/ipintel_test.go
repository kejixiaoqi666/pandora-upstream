package ipintel

import (
	"compress/gzip"
	"errors"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

const sample = `# 注释行
1.0.0.0	1.0.0.255	13335	US	CLOUDFLARENET
1.0.1.0	1.0.3.255	0	None	Not routed
1.0.4.0	1.0.7.255	38803	AU	GTELECOM-AS-AP Gtelecom Pty Ltd
10.0.0.0	10.0.0.0	64500	None	SINGLE-ADDRESS
119.28.0.0	119.29.255.255	132203	cn	TENCENT-NET-AP-CN Tencent Building
2001:db8::	2001:db8:ffff:ffff:ffff:ffff:ffff:ffff	64501	DE	EXAMPLE-V6
2606:4700::	2606:4700:ffff:ffff:ffff:ffff:ffff:ffff	13335	US	CLOUDFLARENET
`

func parse(t *testing.T, s string) *Table {
	t.Helper()
	tab, err := ParseIP2ASN(strings.NewReader(s), DefaultParseLimits)
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

func TestLookupV4Boundaries(t *testing.T) {
	tab := parse(t, sample)
	cases := []struct {
		ip   string
		ok   bool
		asn  uint32
		ctry string
		name string
	}{
		{"1.0.0.0", true, 13335, "US", "CLOUDFLARENET"},
		{"1.0.0.255", true, 13335, "US", "CLOUDFLARENET"},
		{"1.0.1.0", false, 0, "", ""},   // AS0（未路由）不进表
		{"1.0.3.255", false, 0, "", ""}, // 同上
		{"1.0.4.0", true, 38803, "AU", "GTELECOM-AS-AP Gtelecom Pty Ltd"},
		{"1.0.7.255", true, 38803, "AU", "GTELECOM-AS-AP Gtelecom Pty Ltd"},
		{"1.0.8.0", false, 0, "", ""},
		{"0.255.255.255", false, 0, "", ""}, // 第一个区间之前
		{"10.0.0.0", true, 64500, "", "SINGLE-ADDRESS"},
		{"10.0.0.1", false, 0, "", ""},
		{"119.29.29.29", true, 132203, "CN", "TENCENT-NET-AP-CN Tencent Building"}, // 国家小写会规整成大写
		{"255.255.255.255", false, 0, "", ""},
	}
	for _, c := range cases {
		got, ok := tab.Lookup(netip.MustParseAddr(c.ip))
		if ok != c.ok || got.ASN != c.asn || got.Country != c.ctry || got.Name != c.name {
			t.Errorf("%s = %+v,%v；期望 %d %q %q ok=%v", c.ip, got, ok, c.asn, c.ctry, c.name, c.ok)
		}
	}
}

func TestLookupV6AndMapped(t *testing.T) {
	tab := parse(t, sample)
	if i, ok := tab.Lookup(netip.MustParseAddr("2606:4700:4700::1111")); !ok || i.ASN != 13335 {
		t.Fatalf("v6 命中不对：%+v %v", i, ok)
	}
	if i, ok := tab.Lookup(netip.MustParseAddr("2001:db8:ffff:ffff:ffff:ffff:ffff:ffff")); !ok || i.ASN != 64501 {
		t.Fatalf("v6 区间末尾：%+v %v", i, ok)
	}
	if _, ok := tab.Lookup(netip.MustParseAddr("2001:db9::")); ok {
		t.Fatal("区间之外不该命中")
	}
	if _, ok := tab.Lookup(netip.MustParseAddr("2001:db7:ffff::")); ok {
		t.Fatal("区间之前不该命中")
	}
	// ::ffff:1.0.0.1 按 v4 查
	if i, ok := tab.Lookup(netip.MustParseAddr("::ffff:1.0.0.1")); !ok || i.ASN != 13335 {
		t.Fatalf("4in6 应按 v4 查：%+v %v", i, ok)
	}
}

func TestLookupNilAndInvalid(t *testing.T) {
	var tab *Table
	if _, ok := tab.Lookup(netip.MustParseAddr("1.0.0.1")); ok {
		t.Fatal("nil 表不该命中")
	}
	if _, ok := parse(t, sample).Lookup(netip.Addr{}); ok {
		t.Fatal("无效地址不该命中")
	}
	if (*Table)(nil).Stats() != (Stats{}) {
		t.Fatal("nil 表规模应为零值")
	}
}

func TestParseStats(t *testing.T) {
	st := parse(t, sample).Stats()
	// v4：1.0.0.0/24（256）、1.0.4.0–1.0.7.255（1024）、10.0.0.0（1）、119.28.0.0–119.29.255.255（131072）
	if st.Rows4 != 4 || st.Rows6 != 2 || st.ASNs != 5 || st.Addrs4 != 256+1024+1+131072 || st.Malformed != 0 {
		t.Fatalf("规模不对：%+v", st)
	}
}

func TestParseRejects(t *testing.T) {
	good := "1.0.0.0\t1.0.0.255\t13335\tUS\tX\n"
	cases := map[string]string{
		"空":            "",
		"只有注释":         "# a\n# b\n",
		"只有 AS0":       "1.0.0.0\t1.0.0.255\t0\tNone\tNot routed\n",
		"v4 重叠":        good + "1.0.0.128\t1.0.1.255\t1\tUS\tY\n",
		"v4 首尾相接多一个地址": good + "1.0.0.255\t1.0.1.255\t2\tUS\tY\n",
		"v6 首尾相接多一个地址": "2001:db8::\t2001:db8::ff\t1\tUS\tY\n2001:db8::ff\t2001:db8::1ff\t2\tUS\tZ\n",
		"v6 跨 /64 的重叠": "2001:db8::\t2001:db8:0:ffff::1\t1\tUS\tY\n2001:db8:0:5::\t2001:db8:0:5::ff\t2\tUS\tZ\n",
		"v4 包含":        "1.0.0.0\t1.0.255.255\t1\tUS\tY\n" + "1.0.1.0\t1.0.1.255\t2\tUS\tZ\n",
		"v6 重叠":        "2001:db8::\t2001:db8::ff\t1\tUS\tY\n2001:db8::80\t2001:db8::1ff\t2\tUS\tZ\n",
		"坏行过多":         good + "garbage\nmore garbage\n",
	}
	for name, in := range cases {
		if _, err := ParseIP2ASN(strings.NewReader(in), DefaultParseLimits); !errors.Is(err, ErrBadData) {
			t.Errorf("%s: 应整份拒绝，得到 %v", name, err)
		}
	}
}

// 首尾正好相邻（前一个止于 .255，后一个起于 .0）是合法的，不能被当成重叠。
func TestParseAdjacentRangesAccepted(t *testing.T) {
	tab := parse(t, "1.0.0.0\t1.0.0.255\t1\tUS\tA\n1.0.1.0\t1.0.1.255\t2\tUS\tB\n2001:db8::\t2001:db8::ff\t3\tUS\tC\n2001:db8::100\t2001:db8::1ff\t4\tUS\tD\n")
	for ip, asn := range map[string]uint32{"1.0.0.255": 1, "1.0.1.0": 2, "2001:db8::ff": 3, "2001:db8::100": 4} {
		if i, ok := tab.Lookup(netip.MustParseAddr(ip)); !ok || i.ASN != asn {
			t.Errorf("%s = %+v %v", ip, i, ok)
		}
	}
}

func TestParseBadLines(t *testing.T) {
	// 坏行类型：列不够、地址坏、ASN 非数字、起点大于终点、地址族混用
	bad := "1.0.0.0\n" +
		"x\t1.0.0.9\t1\tUS\tN\n" +
		"1.0.0.0\t1.0.0.9\tabc\tUS\tN\n" +
		"1.0.0.9\t1.0.0.0\t1\tUS\tN\n" +
		"1.0.0.0\t::1\t1\tUS\tN\n"
	good := ""
	for i := 0; i < 1000; i++ { // 5 条坏行占 5/1005，超过缺省 0.1%
		good += "20." + itoa(i/256) + "." + itoa(i%256) + ".0\t20." + itoa(i/256) + "." + itoa(i%256) + ".255\t7\tUS\tG\n"
	}
	if _, err := ParseIP2ASN(strings.NewReader(bad+good), DefaultParseLimits); !errors.Is(err, ErrBadData) {
		t.Fatalf("5 条坏行超过 0.1%% 应拒绝：%v", err)
	}
	lim := DefaultParseLimits
	lim.MaxBadRatio = 0.01
	tab, err := ParseIP2ASN(strings.NewReader(bad+good), lim)
	if err != nil {
		t.Fatal(err)
	}
	if tab.Stats().Malformed != 5 || tab.Stats().Rows4 != 1000 {
		t.Fatalf("坏行应被丢弃并计数：%+v", tab.Stats())
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

func TestParseRowLimit(t *testing.T) {
	lim := DefaultParseLimits
	lim.MaxRows = 3
	in := "1.0.0.0\t1.0.0.255\t1\tUS\tA\n2.0.0.0\t2.0.0.255\t2\tUS\tB\n3.0.0.0\t3.0.0.255\t3\tUS\tC\n4.0.0.0\t4.0.0.255\t4\tUS\tD\n"
	if _, err := ParseIP2ASN(strings.NewReader(in), lim); !errors.Is(err, ErrBadData) {
		t.Fatalf("超过行数上限应拒绝：%v", err)
	}
	lim.MaxLineBytes = 16
	if _, err := ParseIP2ASN(strings.NewReader("1.0.0.0\t1.0.0.255\t1\tUS\t"+strings.Repeat("N", 100)+"\n"), lim); !errors.Is(err, ErrBadData) {
		t.Fatalf("超长行应拒绝：%v", err)
	}
}

func TestParseUnsortedInputIsSorted(t *testing.T) {
	in := "5.0.0.0\t5.0.0.255\t5\tUS\tE\n1.0.0.0\t1.0.0.255\t1\tUS\tA\n3.0.0.0\t3.0.0.255\t3\tUS\tC\n"
	tab := parse(t, in)
	for ip, asn := range map[string]uint32{"1.0.0.9": 1, "3.0.0.9": 3, "5.0.0.9": 5} {
		if i, ok := tab.Lookup(netip.MustParseAddr(ip)); !ok || i.ASN != asn {
			t.Errorf("%s = %+v %v", ip, i, ok)
		}
	}
}

func TestCheckReplace(t *testing.T) {
	floor := Floor{Rows4: 100, Rows6: 10, ASNs: 20}
	prev := Stats{Rows4: 1000, Rows6: 200, ASNs: 300, Addrs4: 1 << 30}
	ok := Stats{Rows4: 1000, Rows6: 200, ASNs: 300, Addrs4: 1 << 30}
	cases := []struct {
		name       string
		prev, next Stats
		want       bool // 是否应拒绝
	}{
		{"首次满足下限", Stats{}, ok, false},
		{"首次低于 v4 下限", Stats{}, Stats{Rows4: 99, Rows6: 200, ASNs: 300, Addrs4: 1}, true},
		{"首次低于 v6 下限", Stats{}, Stats{Rows4: 1000, Rows6: 9, ASNs: 300, Addrs4: 1}, true},
		{"首次低于 ASN 下限", Stats{}, Stats{Rows4: 1000, Rows6: 200, ASNs: 19, Addrs4: 1}, true},
		{"持平", prev, ok, false},
		{"增长", prev, Stats{Rows4: 5000, Rows6: 900, ASNs: 900, Addrs4: 1 << 31}, false},
		{"v4 缩水 29%", prev, Stats{Rows4: 710, Rows6: 200, ASNs: 300, Addrs4: 1 << 30}, false},
		{"v4 缩水 31%", prev, Stats{Rows4: 690, Rows6: 200, ASNs: 300, Addrs4: 1 << 30}, true},
		{"v6 缩水 31%", prev, Stats{Rows4: 1000, Rows6: 138, ASNs: 300, Addrs4: 1 << 30}, true},
		{"地址数缩水 31%", prev, Stats{Rows4: 1000, Rows6: 200, ASNs: 300, Addrs4: (1 << 30) * 69 / 100}, true},
	}
	for _, c := range cases {
		err := CheckReplace(c.prev, c.next, floor)
		if (err != nil) != c.want {
			t.Errorf("%s: err=%v，期望拒绝=%v", c.name, err, c.want)
		}
		if err != nil && !errors.Is(err, ErrBadData) {
			t.Errorf("%s: 错误应包住 ErrBadData：%v", c.name, err)
		}
	}
}

// 真实数据冒烟：只在设了 IPINTEL_REAL_FILE（iptoasn 的 ip2asn-combined.tsv.gz）时跑，量解析耗时、内存与几个已知地址。
func TestRealDatasetSmoke(t *testing.T) {
	path := os.Getenv("IPINTEL_REAL_FILE")
	if path == "" {
		t.Skip("未设 IPINTEL_REAL_FILE")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	tab, err := ParseIP2ASN(zr, DefaultParseLimits)
	if err != nil {
		t.Fatal(err)
	}
	st := tab.Stats()
	t.Logf("解析耗时 %v，规模 %+v", time.Since(start), st)
	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("表常驻内存约 %.1f MB", float64(after.HeapAlloc-before.HeapAlloc)/(1<<20))
	if err := CheckReplace(Stats{}, st, DefaultFloor); err != nil {
		t.Fatalf("真实数据应满足下限：%v", err)
	}
	for ip, want := range map[string]uint32{"8.8.8.8": 15169, "1.1.1.1": 13335, "223.5.5.5": 45102, "119.29.29.29": 132203, "2606:4700:4700::1111": 13335} {
		got, ok := tab.Lookup(netip.MustParseAddr(ip))
		if !ok || got.ASN != want {
			t.Errorf("%s = %+v %v，期望 AS%d", ip, got, ok, want)
		}
	}
	lookups := 0
	begin := time.Now()
	for i := 0; i < 2_000_000; i++ {
		n := uint32(i) * 2654435761
		tab.Lookup(netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}))
		lookups++
	}
	t.Logf("%d 次查询 %v（%.0f ns/次）", lookups, time.Since(begin), float64(time.Since(begin).Nanoseconds())/float64(lookups))
}

package geoip

import (
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func mustRange(t *testing.T, cidr string) addrRange {
	t.Helper()
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := rangeOfIPNet(n)
	if !ok {
		t.Fatalf("%s 转不成区间", cidr)
	}
	return r
}

func prefixStrings(ps []netip.Prefix) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.String()
	}
	return out
}

func TestRangesToPrefixes(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		// 相邻两半合成一段
		{[]string{"10.0.0.0/25", "10.0.0.128/25"}, []string{"10.0.0.0/24"}},
		// 重叠、包含与乱序
		{[]string{"10.0.1.0/24", "10.0.0.0/16", "10.1.0.0/16"}, []string{"10.0.0.0/15"}},
		// 不对齐的区间拆成最少的 CIDR：1.0.0.1–1.0.0.6
		{[]string{"1.0.0.1/32", "1.0.0.2/31", "1.0.0.4/31", "1.0.0.6/32"}, []string{"1.0.0.1/32", "1.0.0.2/31", "1.0.0.4/31", "1.0.0.6/32"}},
		// v4 在前、v6 在后，v6 相邻合并
		{[]string{"2001:db8:1::/48", "8.8.8.0/24", "2001:db8::/48"}, []string{"8.8.8.0/24", "2001:db8::/47"}},
		// 地址空间的两端
		{[]string{"255.255.255.0/24", "0.0.0.0/8"}, []string{"0.0.0.0/8", "255.255.255.0/24"}},
		{[]string{"::/1", "8000::/1"}, []string{"::/0"}},
		// 映射形式的 v4（::ffff:a.b.c.d/96+n）按 v4 算
		{[]string{"::ffff:192.0.2.0/120"}, []string{"192.0.2.0/24"}},
	}
	for _, c := range cases {
		var rs []addrRange
		for _, s := range c.in {
			rs = append(rs, mustRange(t, s))
		}
		if got := prefixStrings(rangesToPrefixes(rs)); !slices.Equal(got, c.want) {
			t.Errorf("%v → %v，期望 %v", c.in, got, c.want)
		}
	}
	if got := rangesToPrefixes(nil); got == nil || len(got) != 0 {
		t.Errorf("没有网段应得空切片（非 nil），得 %v", got)
	}
}

// 随机区间：拆出来的 CIDR 覆盖的地址集合与输入完全相同（逐地址比对一个 /20 的小空间）。
func TestRangesToPrefixesCoverage(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	const base = 0x0a000000
	for round := 0; round < 200; round++ {
		in := map[uint32]bool{}
		var rs []addrRange
		for i := 0; i < 1+rnd.IntN(6); i++ {
			lo := base + uint32(rnd.IntN(4096))
			hi := min(lo+uint32(rnd.IntN(300)), base+4095)
			rs = append(rs, addrRange{lo: u128{lo: uint64(lo)}, hi: u128{lo: uint64(hi)}})
			for a := lo; a <= hi; a++ {
				in[a] = true
			}
		}
		got := map[uint32]bool{}
		for _, p := range rangesToPrefixes(rs) {
			b := p.Addr().As4()
			start := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
			for a := uint64(start); a < uint64(start)+1<<(32-p.Bits()); a++ {
				if got[uint32(a)] {
					t.Fatalf("第 %d 轮：%s 与别的网段重叠", round, p)
				}
				got[uint32(a)] = true
			}
		}
		if len(got) != len(in) {
			t.Fatalf("第 %d 轮：覆盖 %d 个地址，期望 %d", round, len(got), len(in))
		}
		for a := range in {
			if !got[a] {
				t.Fatalf("第 %d 轮：漏了 %d", round, a)
			}
		}
	}
}

// fakeCountrySets 造一个不读文件的 CountrySets：城市库路径是假的，遍历换成桩。
func fakeCountrySets(built time.Time, scan func(map[string]bool) (map[string][]netip.Prefix, int64, error)) (*CountrySets, *External) {
	ext := &External{city: &extFile{path: "city.mmdb", built: built}}
	c := NewCountrySets(ext, nil)
	c.scan = func(_ string, codes map[string]bool) (map[string][]netip.Prefix, int64, error) { return scan(codes) }
	return c, ext
}

func setBuilt(ext *External, built time.Time) {
	ext.mu.Lock()
	defer ext.mu.Unlock()
	ext.city.built = built
}

func waitReady(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("等不到算完的回调")
	}
}

func TestCountrySetsBackground(t *testing.T) {
	v1 := time.Unix(1000, 0)
	var scans atomic.Int32
	version := atomic.Int64{}
	version.Store(v1.Unix())
	c, ext := fakeCountrySets(v1, func(codes map[string]bool) (map[string][]netip.Prefix, int64, error) {
		scans.Add(1)
		out := map[string][]netip.Prefix{}
		for code := range codes {
			out[code] = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
		}
		return out, version.Load(), nil
	})
	ready := make(chan struct{}, 4)
	c.OnReady(func() { ready <- struct{}{} })

	// 第一次问：没算好，后台开算；算完回调，再问就有
	if _, _, ok, _ := c.CountryPrefixes("CN"); ok {
		t.Fatal("第一次问不应已算好")
	}
	waitReady(t, ready)
	p, v, ok, _ := c.CountryPrefixes("cn")
	if !ok || v != v1.Unix() || len(p) != 1 {
		t.Fatalf("算完应有结果：%v %d %v", p, v, ok)
	}
	if scans.Load() != 1 {
		t.Fatalf("应只遍历一次，得 %d", scans.Load())
	}

	// 库换新：先照旧给上一版，同时后台重算；算完拿到新版
	v2 := time.Unix(2000, 0)
	version.Store(v2.Unix())
	setBuilt(ext, v2)
	if _, v, ok, _ := c.CountryPrefixes("cn"); !ok || v != v1.Unix() {
		t.Fatalf("换库期间应照旧给上一版：%d %v", v, ok)
	}
	waitReady(t, ready)
	if _, v, ok, _ := c.CountryPrefixes("cn"); !ok || v != v2.Unix() {
		t.Fatalf("重算后应是新版：%d %v", v, ok)
	}

	// 文件比 External 新（文件已换、External 还没换上）：不来回重算
	version.Store(3000)
	setBuilt(ext, time.Unix(2500, 0))
	_, _, _, _ = c.CountryPrefixes("us") // 新国家触发一轮，读到 3000 版
	waitReady(t, ready)
	n := scans.Load()
	if _, v, ok, _ := c.CountryPrefixes("us"); !ok || v != 3000 {
		t.Fatalf("应拿到文件版本：%d %v", v, ok)
	}
	time.Sleep(50 * time.Millisecond)
	if scans.Load() != n {
		t.Fatalf("结果比 External 新时不应再遍历：%d → %d", n, scans.Load())
	}
}

func TestNewCountrySetsNeedsCity(t *testing.T) {
	if NewCountrySets(nil, nil) != nil {
		t.Fatal("没有外部库应返回 nil")
	}
	if NewCountrySets(&External{asn: &extFile{path: "asn.mmdb"}}, nil) != nil {
		t.Fatal("只有 ASN 库应返回 nil")
	}
}

// 真库冒烟：设 GEOIP_REAL_CITY_DB 才跑，量 CN、US 的网段数与编码后的大小（规则集上限按它定）。
func TestScanCountriesReal(t *testing.T) {
	path := os.Getenv("GEOIP_REAL_CITY_DB")
	if path == "" {
		t.Skip("没设 GEOIP_REAL_CITY_DB")
	}
	start := time.Now()
	sets, version, err := scanCountries(path, map[string]bool{"cn": true, "us": true, "jp": true, "xx": true})
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"cn", "us", "jp", "xx"} {
		bytes := 0
		for _, p := range sets[code] {
			bytes += len(p.String()) + 3
		}
		t.Logf("%s：%d 条 CIDR，约 %d 字节", code, len(sets[code]), bytes)
	}
	t.Logf("version=%d 耗时 %v", version, time.Since(start))
	if len(sets["cn"]) < 1000 || len(sets["xx"]) != 0 { // DB-IP 把未知地区记作 ZZ，测试用没人用的 xx
		t.Fatalf("结果不合常理：cn %d、xx %d", len(sets["cn"]), len(sets["xx"]))
	}
}

// 遍历失败：还没有结果的国家报错（不是一直「准备中」）；之后成功一轮就清掉错误。
func TestCountrySetsScanFailure(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	c, _ := fakeCountrySets(time.Unix(1000, 0), func(codes map[string]bool) (map[string][]netip.Prefix, int64, error) {
		if fail.Load() {
			return nil, 0, errors.New("坏库")
		}
		out := map[string][]netip.Prefix{}
		for code := range codes {
			out[code] = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
		}
		return out, 1000, nil
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, ok, err := c.CountryPrefixes("cn")
		if ok {
			t.Fatal("遍历失败时不应有结果")
		}
		if err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("遍历失败后应报错")
		}
		time.Sleep(5 * time.Millisecond)
	}
	fail.Store(false)
	for {
		_, _, ok, err := c.CountryPrefixes("cn")
		if ok && err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("恢复后应有结果")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

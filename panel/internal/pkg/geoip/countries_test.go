package geoip

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
)

// writeCountryMMDB 造一份虚构的城市库（IPv6 树，含 IPv4 子树），网段 → 国家码。
func writeCountryMMDB(t *testing.T, path string, nets map[string]string) {
	t.Helper()
	w, err := mmdbwriter.New(mmdbwriter.Options{DatabaseType: "DBIP-City-Lite", IPVersion: 6, RecordSize: 28, IncludeReservedNetworks: true})
	if err != nil {
		t.Fatal(err)
	}
	for cidr, code := range nets {
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Insert(n, mmdbtype.Map{"country": mmdbtype.Map{"iso_code": mmdbtype.String(code)}}); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteTo(f); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func prefixStrings(ps []netip.Prefix) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.String()
	}
	return out
}

// 整库遍历按国家取网段：相邻的段合并成最少的 CIDR，v4 在前；别的国家、没被问到的国家不混进来；
// 问到了但库里没有的国家给空。
func TestScanCountriesMergesPerCountry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "city.mmdb")
	writeCountryMMDB(t, path, map[string]string{
		// 两个相邻的 /25 合成一个 /24；后面一个不相邻的 /26 单列
		"198.51.100.0/25":    "XA",
		"198.51.100.128/25":  "XA",
		"203.0.113.64/26":    "XA",
		"192.0.2.0/24":       "XB",
		"2001:db8::/33":      "XA",
		"2001:db8:8000::/33": "XA",
		"3fff:1::/64":        "XB",
	})
	sets, version, err := scanCountries(path, map[string]bool{"xa": true, "xc": true})
	if err != nil {
		t.Fatal(err)
	}
	if version <= 0 {
		t.Fatalf("应带库构建时间，得 %d", version)
	}
	want := []string{"198.51.100.0/24", "203.0.113.64/26", "2001:db8::/32"}
	if got := prefixStrings(sets["xa"]); !slices.Equal(got, want) {
		t.Fatalf("XA 的网段 = %v，应 %v", got, want)
	}
	if got, ok := sets["xc"]; !ok || len(got) != 0 {
		t.Fatalf("库里没有的国家应给空（键在），得 %v %v", got, ok)
	}
	if _, ok := sets["xb"]; ok {
		t.Fatal("没被问到的国家不该算")
	}
}

// 后台算：第一次问 ready=false，算完回调一次，再问拿到结果；一轮失败时还没结果的国家报错（跳过、不永远「准备中」），
// 过了重试间隔再回调，下一轮成功后恢复。
func TestCountrySetsBackgroundAndFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "city.mmdb")
	writeCountryMMDB(t, path, map[string]string{"198.51.100.0/24": "XA", "192.0.2.0/24": "XB"})
	ext, err := OpenExternal(path, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	c := NewCountrySets(ext, nil)
	c.retry = 10 * time.Millisecond
	var fail atomic.Bool
	fail.Store(true)
	c.scan = func(p string, codes map[string]bool) (map[string][]netip.Prefix, int64, error) {
		if fail.Load() {
			return nil, 0, errors.New("坏库")
		}
		return scanCountries(p, codes)
	}
	notified := make(chan struct{}, 8)
	c.OnReady(func() { notified <- struct{}{} })
	wait := func() {
		t.Helper()
		select {
		case <-notified:
		case <-time.After(5 * time.Second):
			t.Fatal("等不到回调")
		}
	}

	if _, _, ready, err := c.CountryPrefixes("XA"); ready || err != nil {
		t.Fatalf("第一次问应在算（ready=false、无错），得 ready=%v err=%v", ready, err)
	}
	wait() // 失败后过了重试间隔回调
	if _, _, ready, err := c.CountryPrefixes("xa"); ready || err == nil {
		t.Fatalf("遍历失败后还没结果的国家应报错，得 ready=%v err=%v", ready, err)
	}
	fail.Store(false)
	// 上一句问的时候又起了一轮：它可能在改回之前就跑完（又失败），那就等它的重试回调再问一次，下一轮一定成功
	var got []netip.Prefix
	var version int64
	var ready bool
	for range 3 {
		wait()
		if got, version, ready, err = c.CountryPrefixes("xa"); ready {
			break
		}
	}
	if !ready || err != nil || version <= 0 || !slices.Equal(prefixStrings(got), []string{"198.51.100.0/24"}) {
		t.Fatalf("恢复后应拿到结果，得 %v %d %v %v", got, version, ready, err)
	}
	// 新问到的国家：已算好的照常返回，新的在算
	if _, _, ready, _ := c.CountryPrefixes("xb"); ready {
		t.Fatal("新问到的国家第一次应在算")
	}
	wait()
	if got, _, ready, _ := c.CountryPrefixes("xb"); !ready || !slices.Equal(prefixStrings(got), []string{"192.0.2.0/24"}) {
		t.Fatalf("XB 应算好，得 %v %v", got, ready)
	}
	if got, _, ready, _ := c.CountryPrefixes("xa"); !ready || len(got) != 1 {
		t.Fatal("XA 的结果应留着")
	}
}

func TestNewCountrySetsWithoutCityDB(t *testing.T) {
	if NewCountrySets(nil, nil) != nil {
		t.Fatal("没有外部库应返回 nil")
	}
}

// 城市库在面板启动之后才放上（只先有 ASN 库）：没有时报 ErrNoCityDB（跳过写原因，不永远「在算」）；
// 放上后 Reload 接上、回调重算，算完 OnReady 通知，再问拿到网段。
func TestCountrySetsCityArrivesAfterStart(t *testing.T) {
	dir := t.TempDir()
	city, asn := filepath.Join(dir, "city.mmdb"), filepath.Join(dir, "asn.mmdb")
	writeCountryMMDB(t, asn, map[string]string{"203.0.113.0/24": "XC"}) // 只当「有一份文件」，内容不查
	ext, err := OpenExternal(city, asn, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	c := NewCountrySets(ext, nil)
	if c == nil {
		t.Fatal("配了外部库就应装上，城市库可以之后放")
	}
	notified := make(chan struct{}, 8)
	c.OnReady(func() { notified <- struct{}{} })
	if _, _, ready, err := c.CountryPrefixes("XA"); ready || !errors.Is(err, ErrNoCityDB) {
		t.Fatalf("没有城市库应报 ErrNoCityDB，得 ready=%v err=%v", ready, err)
	}
	writeCountryMMDB(t, city, map[string]string{"198.51.100.0/24": "XA"})
	if !ext.Reload() {
		t.Fatal("新放上的城市库应被接上")
	}
	if p, _ := ext.cityFile(); p != city {
		t.Fatalf("城市库路径应是 %s，得 %q", city, p)
	}
	select {
	case <-notified:
	case <-time.After(5 * time.Second):
		t.Fatal("接上城市库后应重算并回调")
	}
	if got, _, ready, err := c.CountryPrefixes("xa"); !ready || err != nil || !slices.Equal(prefixStrings(got), []string{"198.51.100.0/24"}) {
		t.Fatalf("接上后应拿到网段，得 %v %v %v", got, ready, err)
	}
}

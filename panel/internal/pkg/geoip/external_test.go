package geoip

import (
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
)

// fakeExt 是按地址返回固定结果的外部库，统计查询次数与换新次数。
type fakeExt struct {
	byAddr  map[netip.Addr]ExtLocation
	lookups int
	reloads int
	changed bool
}

func (f *fakeExt) Lookup(a netip.Addr) ExtLocation { f.lookups++; return f.byAddr[a] }
func (f *fakeExt) Reload() bool                    { f.reloads++; return f.changed }
func (f *fakeExt) Close()                          {}

func newResolverWith(ext extSource) *Resolver {
	return &Resolver{cache: expirable.NewLRU[netip.Addr, Location](16, nil, 0), ext: ext}
}

func TestFillFromExternalOnlyFillsMissingParts(t *testing.T) {
	hk := netip.MustParseAddr("208.67.222.222")
	us := netip.MustParseAddr("9.9.9.9")
	cn := netip.MustParseAddr("114.114.114.114")
	r := newResolverWith(&fakeExt{byAddr: map[netip.Addr]ExtLocation{
		hk: {Country: "中国香港", CountryCode: "HK", City: "Hong Kong", ASN: 24429, Org: "Zhejiang Taobao Network Co.,Ltd"},
		us: {Country: "新加坡", Region: "", City: "Singapore", Org: "Amazon.com, Inc."},
		cn: {Country: "中国", Region: "Yunnan", City: "Kunming", Org: "Chinanet"},
	}})

	// ip2region 什么都没有（IPv6、海外段常见）：全部由外部库补，网络性质按组织名重判
	got := r.fillFromExternal(us, Location{})
	if got.Country != "新加坡" || got.City != "Singapore" || got.ISP != "Amazon.com, Inc." || got.Kind != KindDatacenter {
		t.Fatalf("空结果没补全: %+v", got)
	}
	if got.Display != "新加坡 Singapore Amazon.com, Inc." {
		t.Fatalf("展示串: %q", got.Display)
	}

	// ip2region 对国内段已有中文国家省市运营商：外部库一个字也不能混进来
	full := Location{Country: "中国", Region: "云南省", City: "昆明市", ISP: "电信", Kind: KindResidential, Display: "中国 云南省 昆明市 电信"}
	if got := r.fillFromExternal(cn, full); got != full {
		t.Fatalf("完整结果被改动: %+v", got)
	}

	// ip2region 只给到国家与省、缺运营商：只补运营商，不混英文城市；中国香港这类也只补缺的
	partial := Location{Country: "中国", Region: "香港特别行政区"}
	got = r.fillFromExternal(hk, partial)
	if got.City != "" || got.Region != "香港特别行政区" || got.ISP == "" {
		t.Fatalf("部分结果补错: %+v", got)
	}
}

func TestFillFromExternalSkipsLookupWhenComplete(t *testing.T) {
	f := &fakeExt{}
	r := newResolverWith(f)
	loc := Location{Country: "美国", Region: "加利福尼亚", City: "洛杉矶", ISP: "Cogent"}
	if got := r.fillFromExternal(netip.MustParseAddr("208.67.220.220"), loc); got != loc || f.lookups != 0 {
		t.Fatalf("完整结果不该查外部库: got=%+v lookups=%d", got, f.lookups)
	}
}

// 没有任何 xdb、只接了外部库（IPv6 常见）时 Lookup 也能给出归属地，并且结果进缓存。
func TestLookupFallsBackToExternalWhenXdbHasNothing(t *testing.T) {
	a := netip.MustParseAddr("2620:fe::fe")
	f := &fakeExt{byAddr: map[netip.Addr]ExtLocation{a: {Country: "韩国", Region: "Gangwon-do", City: "Chuncheon-si", Org: "Oracle Corporation"}}}
	r := newResolverWith(f)
	got := r.Lookup(a.String())
	if got.Country != "韩国" || got.Kind != KindDatacenter {
		t.Fatalf("兜底失败: %+v", got)
	}
	r.Lookup(a.String())
	if f.lookups != 1 {
		t.Fatalf("第二次应命中缓存，外部库查询 %d 次", f.lookups)
	}
}

func TestMaybeReloadPurgesCacheOnlyWhenChangedAndRespectsInterval(t *testing.T) {
	a := netip.MustParseAddr("2001:db8:101:179::1")
	f := &fakeExt{byAddr: map[netip.Addr]ExtLocation{a: {Country: "美国", Org: "netcup GmbH"}}}
	r := newResolverWith(f)
	now := time.Unix(1_800_000_000, 0)
	r.now = func() time.Time { return now }

	r.Lookup(a.String()) // 第一次：检查一次，没变
	if f.reloads != 1 || f.lookups != 1 {
		t.Fatalf("首次: reloads=%d lookups=%d", f.reloads, f.lookups)
	}
	now = now.Add(time.Minute) // 间隔内不再检查
	r.Lookup(a.String())
	if f.reloads != 1 {
		t.Fatalf("间隔内不该再检查: %d", f.reloads)
	}
	f.changed = true
	f.byAddr[a] = ExtLocation{Country: "德国", Org: "netcup GmbH"}
	now = now.Add(reloadInterval) // 到期：换新并清缓存，旧结果不再返回
	if got := r.Lookup(a.String()); got.Country != "德国" {
		t.Fatalf("换新后仍是旧缓存: %+v", got)
	}
}

// 真实库冒烟：设 GEOIP_REAL_CITY_DB / GEOIP_REAL_ASN_DB 指向 DB-IP Lite 的 mmdb 才跑。
// 同时验证月更用的原子替换（rename 覆盖）后 Reload 能换上新库。
func TestExternalRealFiles(t *testing.T) {
	city, asn := os.Getenv("GEOIP_REAL_CITY_DB"), os.Getenv("GEOIP_REAL_ASN_DB")
	if city == "" || asn == "" {
		t.Skip("未设 GEOIP_REAL_CITY_DB / GEOIP_REAL_ASN_DB")
	}
	dir := t.TempDir()
	cp := func(src, name string) string {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		p := dir + "/" + name
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cp1, ap := cp(city, "city.mmdb"), cp(asn, "asn.mmdb")
	e, err := OpenExternal(cp1, ap, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	x := e.Lookup(netip.MustParseAddr("208.67.222.222"))
	if x.CountryCode != "HK" || x.ASN != 24429 {
		t.Fatalf("阿里香港样例: %+v", x)
	}
	x = e.Lookup(netip.MustParseAddr("8.8.8.8"))
	if x.CountryCode != "US" || x.ASN != 15169 {
		t.Fatalf("Google 样例: %+v", x)
	}
	if info := e.Info(); info.CityBuilt.IsZero() || info.ASNBuilt.IsZero() {
		t.Fatalf("库日期为空: %+v", info)
	}
	if e.Reload() {
		t.Fatal("文件没变不该换库")
	}
	// 原子替换：先写临时文件再 rename 覆盖，与更新脚本做法一致
	b, _ := os.ReadFile(cp1)
	tmp := cp1 + ".new"
	if err := os.WriteFile(tmp, b[:len(b):len(b)], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, time.Now().Add(time.Hour), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, cp1); err != nil {
		t.Fatal(err)
	}
	if !e.Reload() {
		t.Fatal("文件被替换后应换库")
	}
	if e.Lookup(netip.MustParseAddr("208.67.222.222")).CountryCode != "HK" {
		t.Fatal("换库后查询失败")
	}
}

func TestOpenExternalNoFilesIsErrNoDatabase(t *testing.T) {
	if _, err := OpenExternal(" ", "", nil); err != ErrNoDatabase {
		t.Fatalf("两份路径都没配应报 ErrNoDatabase，得到 %v", err)
	}
	// 配了路径、文件还没放：照样打开（空库），放上后 Reload 接上
	e, err := OpenExternal("", t.TempDir()+"/nope.mmdb", nil)
	if err != nil || e.Lookup(netip.MustParseAddr("192.0.2.1")) != (ExtLocation{}) {
		t.Fatalf("文件不在应得到空库，得到 %v", err)
	}
	e.Close()
}

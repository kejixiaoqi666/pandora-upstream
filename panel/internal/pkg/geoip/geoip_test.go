package geoip

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"go.uber.org/zap"
)

func TestParseRegionFillsDisplayAndDropsZeroSegments(t *testing.T) {
	// ip2region 用字面量 "0" 表示缺失，直接展示会冒出一串没意义的零。
	cases := []struct {
		raw         string
		wantDisplay string
		wantCity    string
	}{
		{"中国|北京|北京市|电信|CN", "中国 北京 北京市 电信", "北京市"},
		{"United States|California|0|Google LLC|US", "United States California Google LLC", ""},
		{"中国|0|0|中国教育网|CN", "中国 中国教育网", ""},
	}
	for _, tc := range cases {
		got := parseRegion(tc.raw)
		if got.Display != tc.wantDisplay {
			t.Errorf("%q 的展示串 = %q，期望 %q", tc.raw, got.Display, tc.wantDisplay)
		}
		if got.City != tc.wantCity {
			t.Errorf("%q 的城市 = %q，期望 %q", tc.raw, got.City, tc.wantCity)
		}
	}
}

func TestClassifyNetworkKind(t *testing.T) {
	cases := map[string]NetworkKind{
		"电信":          KindResidential,
		"联通":          KindResidential,
		"中国教育网":       KindEducation,
		"阿里云":         KindDatacenter,
		"华为":          KindUnknown, // 只写「华为」判不出是不是云，不硬猜
		"华为云":         KindDatacenter,
		"阿里":          KindDatacenter, // ip2region 里阿里香港等段 ISP 只写「阿里」
		"腾讯":          KindDatacenter,
		"netcup GmbH": KindDatacenter,
		"Google LLC":  KindDatacenter,
		"移动":          KindMobile,
		"":            KindUnknown,
	}
	for isp, want := range cases {
		if got := classify(isp); got != want {
			t.Errorf("classify(%q) = %q，期望 %q", isp, got, want)
		}
	}
}

// 云厂商的名字里常常带「电信」这类字样（例如电信云计算），机房必须先判，
// 否则会被误标成住宅宽带——那正好是风控最不该搞错的一类。
func TestClassifyDatacenterWinsOverResidentialKeyword(t *testing.T) {
	if got := classify("中国电信云计算公司"); got != KindDatacenter {
		t.Fatalf("电信云计算被判成 %q，应当是机房", got)
	}
}

func TestLookupHandlesSpecialAddresses(t *testing.T) {
	var r *Resolver // nil Resolver：没配数据库时不能 panic
	if got := r.Lookup("127.0.0.1"); got.Kind != KindLoopback {
		t.Errorf("回环地址判成 %q", got.Kind)
	}
	if got := r.Lookup("192.168.1.1"); got.Kind != KindPrivate {
		t.Errorf("内网地址判成 %q", got.Kind)
	}
	if got := r.Lookup("不是IP"); got.Kind != KindUnknown || got.Display != "" {
		t.Errorf("非法输入返回了 %+v", got)
	}
	// 公网地址在没有数据库时应当安静地返回空，而不是崩掉——归属地是锦上
	// 添花，缺了它日志照记。
	if got := r.Lookup("8.8.8.8"); got.Display != "" {
		t.Errorf("无数据库时返回了 %+v", got)
	}
}

func TestOpenEmptyPathReturnsErrNoDatabase(t *testing.T) {
	_, err := Open("", "", zap.NewNop())
	if !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("期望 ErrNoDatabase，得到 %v", err)
	}
	_, err = Open("   ", "", nil)
	if !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("期望 ErrNoDatabase，得到 %v", err)
	}
}

func TestResolverCacheLRUEviction(t *testing.T) {
	r := &Resolver{cache: expirable.NewLRU[netip.Addr, Location](2, nil, 0)}

	addr1 := netip.MustParseAddr("198.51.100.1")
	addr2 := netip.MustParseAddr("198.51.100.2")
	addr3 := netip.MustParseAddr("198.51.100.3")
	loc1 := Location{Country: "测试", Display: "测试 1"}
	loc2 := Location{Country: "测试", Display: "测试 2"}
	loc3 := Location{Country: "测试", Display: "测试 3"}

	r.cache.Add(addr1, loc1)
	r.cache.Add(addr2, loc2)
	r.cache.Add(addr3, loc3)

	if _, ok := r.cache.Get(addr1); ok {
		t.Fatal("198.51.100.1 应已被 LRU 淘汰")
	}
	if got, ok := r.cache.Get(addr2); !ok || got.Display != loc2.Display {
		t.Fatalf("198.51.100.2 应在缓存中，得到 ok=%v %+v", ok, got)
	}
	if got, ok := r.cache.Get(addr3); !ok || got.Display != loc3.Display {
		t.Fatalf("198.51.100.3 应在缓存中，得到 ok=%v %+v", ok, got)
	}

	got := r.Lookup("198.51.100.3")
	if got.Display != loc3.Display {
		t.Fatalf("Lookup 应命中缓存，得到 %+v，期望 %+v", got, loc3)
	}
}

// xdb 文件头第 4～7 字节（小端）是生成时间；Versions 把它和外部库日期一起列出。
func TestVersionsReadXdbHeader(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v4.xdb")
	hdr := make([]byte, 256)
	binary.LittleEndian.PutUint32(hdr[4:], 1786003226) // 2026-08-06 08:00:26 UTC
	if err := os.WriteFile(p, hdr, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := xdbBuilt(p); got != 1786003226 {
		t.Fatalf("xdbBuilt=%d", got)
	}
	if got := xdbBuilt(filepath.Join(t.TempDir(), "nope.xdb")); got != 0 {
		t.Fatalf("文件不存在应为 0：%d", got)
	}
	r := &Resolver{}
	r.v4Built.Store(1786003226)
	vs := r.Versions()
	if len(vs) != 1 || vs[0].Name != "ip2region IPv4 库" || vs[0].BuiltAt.Format("2006-01-02") != "2026-08-06" {
		t.Fatalf("Versions=%+v", vs)
	}
	if (*Resolver)(nil).Versions() != nil {
		t.Fatal("nil Resolver 应返回 nil")
	}
}

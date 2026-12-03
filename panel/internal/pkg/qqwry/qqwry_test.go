package qqwry

import (
	"encoding/binary"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func gbk(t *testing.T, s string) []byte {
	t.Helper()
	b, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return append(b, 0)
}

func u24(n int) []byte { return []byte{byte(n), byte(n >> 8), byte(n >> 16)} }

func ip(a, b, c, d byte) uint32 { return uint32(a)<<24 | uint32(b)<<16 | uint32(c)<<8 | uint32(d) }

// build 拼一个只有三段的小库（虚构数据）：
// 192.0.2.0/24 直写；198.51.100.0/24 地区重定向到前一段的地区串；203.0.113.0/24 是占位数据。
func build(t *testing.T) []byte {
	t.Helper()
	buf := make([]byte, 8)
	put := func(end uint32, body ...[]byte) int {
		off := len(buf)
		buf = binary.LittleEndian.AppendUint32(buf, end)
		for _, b := range body {
			buf = append(buf, b...)
		}
		return off
	}
	regionOff := len(buf) + 4
	r1 := put(ip(192, 0, 2, 255), gbk(t, "示例省示例市"), gbk(t, "示例大学计算中心"))
	r2 := put(ip(198, 51, 100, 255), append([]byte{redirectShort}, u24(regionOff)...), gbk(t, "示例云机房"))
	r3 := put(ip(203, 0, 113, 255), gbk(t, "CZ88.NET"), gbk(t, "  "))
	first := len(buf)
	for _, e := range []struct {
		start uint32
		rec   int
	}{{ip(192, 0, 2, 0), r1}, {ip(198, 51, 100, 0), r2}, {ip(203, 0, 113, 0), r3}} {
		buf = binary.LittleEndian.AppendUint32(buf, e.start)
		buf = append(buf, u24(e.rec)...)
	}
	binary.LittleEndian.PutUint32(buf[0:], uint32(first))
	binary.LittleEndian.PutUint32(buf[4:], uint32(len(buf)-indexSize))
	return buf
}

func open(t *testing.T, b []byte) *DB {
	t.Helper()
	p := filepath.Join(t.TempDir(), "qqwry.dat")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLookup(t *testing.T) {
	d := open(t, build(t))
	cases := []struct{ addr, want string }{
		{"192.0.2.9", "示例省示例市 示例大学计算中心"},
		{"::ffff:192.0.2.9", "示例省示例市 示例大学计算中心"}, // 映射地址按 IPv4 查
		{"198.51.100.200", "示例省示例市 示例云机房"},      // 地区走重定向
		{"203.0.113.5", ""}, // 占位数据当没有
		{"192.0.3.1", ""},   // 落在段与段之间的空隙
		{"10.0.0.1", ""},    // 小于第一段
		{"2001:db8::1", ""}, // IPv6 不支持
	}
	for _, c := range cases {
		if got := d.Lookup(netip.MustParseAddr(c.addr)); got != c.want {
			t.Errorf("%s: 得到 %q，要 %q", c.addr, got, c.want)
		}
	}
}

func TestOpenRejectsBadFile(t *testing.T) {
	dir := t.TempDir()
	for name, b := range map[string][]byte{"short": {1, 2, 3}, "range": make([]byte, 64)} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(p); err == nil {
			t.Errorf("%s: 坏文件应拒绝", name)
		}
	}
}

// 重定向成环的坏数据不能死循环，也不能越界 panic。
func TestLookupSurvivesCorruptRecord(t *testing.T) {
	b := build(t)
	// 第一条记录的地区串改成指向自己的重定向
	b[12] = redirectShort
	copy(b[13:16], u24(12))
	d := open(t, b)
	_ = d.Lookup(netip.MustParseAddr("192.0.2.9"))
}

// 库末尾那条「纯真网络 / YYYY年MM月DD日IP数据」记录给出库日期；没有这条记录就是零值。
func TestBuilt(t *testing.T) {
	mk := func(country, area string) []byte {
		buf := make([]byte, 8)
		off := len(buf)
		buf = binary.LittleEndian.AppendUint32(buf, ip(255, 255, 255, 255))
		buf = append(buf, gbk(t, country)...)
		buf = append(buf, gbk(t, area)...)
		first := len(buf)
		buf = binary.LittleEndian.AppendUint32(buf, ip(255, 255, 255, 0))
		buf = append(buf, u24(off)...)
		binary.LittleEndian.PutUint32(buf[0:], uint32(first))
		binary.LittleEndian.PutUint32(buf[4:], uint32(first))
		return buf
	}
	got := open(t, mk("纯真网络", "2024年09月25日IP数据")).Built()
	if want := time.Date(2024, 9, 25, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("库日期 %v，期望 %v", got, want)
	}
	if got := open(t, mk("纯真网络", "没有日期")).Built(); !got.IsZero() {
		t.Fatalf("没有日期应为零值：%v", got)
	}
}

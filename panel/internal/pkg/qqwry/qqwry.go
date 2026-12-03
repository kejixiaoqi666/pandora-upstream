// Package qqwry 读纯真 IPv4 离线库（qqwry.dat），给后台 IP 画像补「归属单位」文本。
//
// 纯真的价值在于 ip2region 没有的那一段：同一网段的使用单位（学校院所、公司、机房名）。
// 它只用于后台人工查看，不参与任何判定，也不对用户侧展示。
//
// 文件格式：头部 8 字节是索引区起止偏移（小端）；索引每条 7 字节（起始 IP 4 字节 + 记录偏移 3 字节）；
// 记录是「结束 IP + 地区串 + 单位串」，字符串为 GBK，以 0 结尾，可用 1/2 开头的重定向复用。
// 数据文件不进仓库，由部署放到配置的路径；没有这个文件时，IP 画像的归属单位只用外部库。
package qqwry

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// 记录里的重定向类型。
const (
	redirectLong  = 1 // 地区和单位都在别处
	redirectShort = 2 // 只有地区在别处
	maxHops       = 8 // 重定向最多跟这么多层，防坏文件死循环
	indexSize     = 7
)

// placeholder 是库里「没有数据」的占位串。
var placeholder = []string{"CZ88.NET", "IANA", "IP", "未知", "局域网"}

// DB 是加载进内存的纯真库，只读，可并发使用。
type DB struct {
	b           []byte
	first, last int
}

// ErrFormat 表示文件不是合法的 qqwry.dat。
var ErrFormat = errors.New("qqwry: 文件格式不对")

// Open 把整个文件读进内存（约 25MB）。
func Open(path string) (*DB, error) {
	b, err := os.ReadFile(path) //nolint:gosec // 路径来自管理员配置，不来自请求
	if err != nil {
		return nil, err
	}
	if len(b) < 8 {
		return nil, ErrFormat
	}
	d := &DB{b: b, first: int(binary.LittleEndian.Uint32(b[0:4])), last: int(binary.LittleEndian.Uint32(b[4:8]))}
	if d.first < 8 || d.last < d.first || d.last+indexSize > len(b) || (d.last-d.first)%indexSize != 0 {
		return nil, ErrFormat
	}
	return d, nil
}

// Lookup 返回 IPv4 地址的「地区 单位」文本；查不到、占位数据、IPv6 都返回空串。
func (d *DB) Lookup(addr netip.Addr) string {
	addr = addr.Unmap()
	if !addr.Is4() {
		return ""
	}
	a := addr.As4()
	ip := binary.BigEndian.Uint32(a[:])
	// 二分找最后一个起始 IP <= ip 的索引
	lo, hi := 0, (d.last-d.first)/indexSize
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if d.u32(d.first+mid*indexSize) <= ip {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if d.u32(d.first+lo*indexSize) > ip {
		return ""
	}
	rec := d.u24(d.first + lo*indexSize + 4)
	if rec < 0 || rec+4 > len(d.b) || ip > d.u32(rec) {
		return ""
	}
	country, area := d.record(rec + 4)
	return join(clean(country), clean(area))
}

// record 解出记录里的两段字符串。
func (d *DB) record(p int) (country, area string) {
	switch d.at(p) {
	case redirectLong:
		p2 := d.u24(p + 1)
		if d.at(p2) == redirectShort {
			return d.follow(d.u24(p2 + 1)), d.tail(p2 + 4)
		}
		s, n := d.str(p2)
		return s, d.tail(n)
	case redirectShort:
		return d.follow(d.u24(p + 1)), d.tail(p + 4)
	}
	s, n := d.str(p)
	return s, d.tail(n)
}

// tail 读第二段（单位）：可能是重定向。
func (d *DB) tail(p int) string {
	switch d.at(p) {
	case redirectLong, redirectShort:
		return d.follow(d.u24(p + 1))
	}
	s, _ := d.str(p)
	return s
}

// follow 跟重定向读一个字符串。
func (d *DB) follow(p int) string {
	for i := 0; i < maxHops; i++ {
		if t := d.at(p); t != redirectLong && t != redirectShort {
			break
		}
		p = d.u24(p + 1)
	}
	s, _ := d.str(p)
	return s
}

// str 读 GBK 串，返回 UTF-8 文本和下一个偏移。
func (d *DB) str(p int) (string, int) {
	if p < 0 || p >= len(d.b) {
		return "", p
	}
	e := p
	for e < len(d.b) && d.b[e] != 0 {
		e++
	}
	out, err := simplifiedchinese.GBK.NewDecoder().Bytes(d.b[p:e])
	if err != nil {
		return "", e + 1
	}
	return string(out), e + 1
}

func (d *DB) at(p int) byte {
	if p < 0 || p >= len(d.b) {
		return 0
	}
	return d.b[p]
}

func (d *DB) u24(p int) int {
	if p < 0 || p+3 > len(d.b) {
		return -1
	}
	return int(d.b[p]) | int(d.b[p+1])<<8 | int(d.b[p+2])<<16
}

func (d *DB) u32(p int) uint32 {
	if p < 0 || p+4 > len(d.b) {
		return 0
	}
	return binary.LittleEndian.Uint32(d.b[p:])
}

// clean 去掉空白与「没有数据」的占位串。
func clean(s string) string {
	s = strings.TrimSpace(s)
	for _, p := range placeholder {
		if strings.EqualFold(s, p) {
			return ""
		}
	}
	return s
}

func join(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "" || a == b:
		return a
	}
	return a + " " + b
}

// Built 返回库自带的数据日期（索引里最后一条「纯真网络 / 2024年09月25日IP数据」记录）；读不到返回零值。
func (d *DB) Built() time.Time {
	rec := d.u24(d.last + 4)
	if rec < 0 || rec+4 > len(d.b) {
		return time.Time{}
	}
	_, area := d.record(rec + 4)
	var y, m, day int
	if _, err := fmt.Sscanf(area, "%d年%d月%d日", &y, &m, &day); err != nil {
		return time.Time{}
	}
	return time.Date(y, time.Month(m), day, 0, 0, 0, 0, time.UTC)
}

// LookupArea 只返回记录里的「地区」段（国内常是省市，海外常是国名连写地名），给归属地多数表决用；查不到、IPv6 返回空串。
func (d *DB) LookupArea(addr netip.Addr) string {
	full := d.Lookup(addr)
	if full == "" {
		return ""
	}
	area, _, _ := strings.Cut(full, " ")
	return area
}

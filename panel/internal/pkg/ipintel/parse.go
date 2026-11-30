package ipintel

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

// ParseLimits 约束一次解析：行数上限防内存炸，坏行比例上限防整份数据格式变了还被当成功。
type ParseLimits struct {
	MaxRows      int     // 有效区间数上限（v4+v6）
	MaxLineBytes int     // 单行字节上限
	MaxBadRatio  float64 // 坏行占比上限（0–1）
}

// DefaultParseLimits 对应 iptoasn combined（约 72 万行）留约 3 倍余量。
var DefaultParseLimits = ParseLimits{MaxRows: 2_000_000, MaxLineBytes: 4096, MaxBadRatio: 0.001}

// ErrBadData 表示数据整份不可用（重叠、坏行太多、超限、空）。上层据此保留旧数据。
var ErrBadData = errors.New("ipintel: 数据不可用")

// ParseIP2ASN 解析 iptoasn 的制表符格式：`起 止 ASN 国家 名`。空行与 # 开头的行跳过；AS0（未路由）的行丢弃但不算坏行；
// 地址族不一致、起点大于终点、ASN 不是数字的算坏行；坏行比例超限、区间重叠、超过行数上限或一行有效数据都没有，整份拒绝。
func ParseIP2ASN(r io.Reader, lim ParseLimits) (*Table, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, min(4096, lim.MaxLineBytes)), lim.MaxLineBytes)

	t := &Table{}
	metaIdx := map[meta]uint32{}
	asns := map[uint32]struct{}{}
	var total, bad int

	intern := func(country, name string) uint32 {
		k := meta{country: country, name: name}
		if i, ok := metaIdx[k]; ok {
			return i
		}
		i := uint32(len(t.metas)) //nolint:gosec // 元数据条数受 ParseLimits.MaxRows（200 万）约束
		t.metas = append(t.metas, k)
		metaIdx[k] = i
		return i
	}

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		total++
		f := strings.SplitN(line, "\t", 5)
		if len(f) < 3 {
			bad++
			continue
		}
		start, e1 := netip.ParseAddr(strings.TrimSpace(f[0]))
		end, e2 := netip.ParseAddr(strings.TrimSpace(f[1]))
		asn64, e3 := strconv.ParseUint(strings.TrimSpace(f[2]), 10, 32)
		if e1 != nil || e2 != nil || e3 != nil {
			bad++
			continue
		}
		start, end = start.Unmap(), end.Unmap()
		if start.Is4() != end.Is4() || start.Compare(end) > 0 {
			bad++
			continue
		}
		if asn64 == 0 {
			continue
		}
		country, name := "", ""
		if len(f) > 3 {
			country = normCountry(f[3])
		}
		if len(f) > 4 {
			name = strings.TrimSpace(f[4])
		}
		if len(t.v4)+len(t.v6) >= lim.MaxRows {
			return nil, fmt.Errorf("%w: 有效区间超过上限 %d", ErrBadData, lim.MaxRows)
		}
		m := intern(country, name)
		asn := uint32(asn64)
		asns[asn] = struct{}{}
		if start.Is4() {
			a, b := start.As4(), end.As4()
			t.v4 = append(t.v4, v4Range{start: be32(a), end: be32(b), asn: asn, meta: m})
		} else {
			sh, sl := split6(start)
			eh, el := split6(end)
			t.v6 = append(t.v6, v6Range{startHi: sh, startLo: sl, endHi: eh, endLo: el, asn: asn, meta: m})
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%w: 读取失败: %v", ErrBadData, err)
	}
	if total == 0 || len(t.v4)+len(t.v6) == 0 {
		return nil, fmt.Errorf("%w: 没有一行有效数据", ErrBadData)
	}
	if float64(bad) > float64(total)*lim.MaxBadRatio {
		return nil, fmt.Errorf("%w: 坏行 %d / %d 超过比例上限 %.3f", ErrBadData, bad, total, lim.MaxBadRatio)
	}

	sort.Slice(t.v4, func(i, j int) bool { return t.v4[i].start < t.v4[j].start })
	sort.Slice(t.v6, func(i, j int) bool {
		a, b := &t.v6[i], &t.v6[j]
		return a.startHi < b.startHi || (a.startHi == b.startHi && a.startLo < b.startLo)
	})
	var addrs uint64
	for i := range t.v4 {
		if i > 0 && t.v4[i].start <= t.v4[i-1].end {
			return nil, fmt.Errorf("%w: v4 区间重叠 %d", ErrBadData, t.v4[i].start)
		}
		addrs += uint64(t.v4[i].end) - uint64(t.v4[i].start) + 1
	}
	for i := 1; i < len(t.v6); i++ {
		p, c := &t.v6[i-1], &t.v6[i]
		if c.startHi < p.endHi || (c.startHi == p.endHi && c.startLo <= p.endLo) {
			return nil, fmt.Errorf("%w: v6 区间重叠", ErrBadData)
		}
	}
	t.stats = Stats{Rows4: len(t.v4), Rows6: len(t.v6), ASNs: len(asns), Addrs4: addrs, Malformed: bad}
	return t, nil
}

func be32(b [4]byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

// normCountry：两位字母转大写，其余（None、空、乱写）一律当没有。
func normCountry(s string) string {
	s = strings.TrimSpace(s)
	if len(s) != 2 {
		return ""
	}
	s = strings.ToUpper(s)
	if s[0] < 'A' || s[0] > 'Z' || s[1] < 'A' || s[1] > 'Z' {
		return ""
	}
	return s
}

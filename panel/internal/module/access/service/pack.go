package service

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/access/repo"
)

// 旧日打包的块格式（迁移 00169）：一个账号一天的全部 access_daily 行，编成列式、变长整数、flate 压缩的二进制。
// 无损：目标、端口、来源、连接数、失败数、首末时间（微秒）、活跃分钟都原样还原。
//
//	块 = 版本字节(1) + flate( 载荷 )
//	载荷 = 行数 n | 时间基准(µs, 有符号) | 来源表 | 各列依次排开（同一列的值挨在一起，压缩才好）
//	来源表 = 个数 + 每个（种类字节 4/16 + 地址字节）
//	列顺序 = 字典号 | 来源序号 | 端口 | 协议 | 连接数 | 失败数 | 首次(相对基准) | 末次(相对首次) | 目标长度 | 目标字节 | 分钟(个数 + 逐个差分)
//
// 行按（目标, 端口, 协议, 字典号, 来源）排序后写入，相邻行的目标相近，flate 更容易压。
const (
	packVersion = 1
	// packMaxRows、packMaxInflated 是解块时的上限，防坏块吃光内存
	packMaxRows     = 1 << 22
	packMaxInflated = 256 << 20
)

var errPackCorrupt = errors.New("access: 打包块损坏")

type packKey struct {
	origin int64
	src    string
	dst    string
	port   int
	udp    bool
}

func keyOf(r repo.PackRow) packKey { return packKey{r.OriginID, r.Src, r.Dst, r.Port, r.UDP} }

// mergePack 把两批同一账号同一天的行按键合并：连接数、失败数相加，首末时间取更早、更晚，分钟取并集。
func mergePack(a, b []repo.PackRow) []repo.PackRow {
	idx := make(map[packKey]int, len(a)+len(b))
	out := make([]repo.PackRow, 0, len(a)+len(b))
	for _, rows := range [][]repo.PackRow{a, b} {
		for _, r := range rows {
			k := keyOf(r)
			i, ok := idx[k]
			if !ok {
				idx[k] = len(out)
				out = append(out, r)
				continue
			}
			h := &out[i]
			h.Conns += r.Conns
			h.Fail += r.Fail
			if r.FirstAt.Before(h.FirstAt) {
				h.FirstAt = r.FirstAt
			}
			if r.LastAt.After(h.LastAt) {
				h.LastAt = r.LastAt
			}
			h.Minutes = unionMinutes(h.Minutes, r.Minutes)
		}
	}
	return out
}

// unionMinutes 取两份分钟列表（升序大端 uint16）的并集，同库函数 access_minutes_union。
func unionMinutes(a, b []byte) []byte {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	seen := make(map[uint16]struct{}, len(a)/2+len(b)/2)
	var all []uint16
	for _, l := range [][]byte{a, b} {
		for i := 0; i+1 < len(l); i += 2 {
			v := binary.BigEndian.Uint16(l[i:])
			if _, ok := seen[v]; !ok {
				seen[v] = struct{}{}
				all = append(all, v)
			}
		}
	}
	slices.Sort(all)
	out := make([]byte, 0, len(all)*2)
	for _, v := range all {
		out = binary.BigEndian.AppendUint16(out, v)
	}
	return out
}

func cmpPackRow(x, y repo.PackRow) int {
	if c := strings.Compare(x.Dst, y.Dst); c != 0 {
		return c
	}
	if x.Port != y.Port {
		return x.Port - y.Port
	}
	if x.UDP != y.UDP {
		if !x.UDP {
			return -1
		}
		return 1
	}
	if x.OriginID != y.OriginID {
		if x.OriginID < y.OriginID {
			return -1
		}
		return 1
	}
	return strings.Compare(x.Src, y.Src)
}

// encodePack 把一个账号一天的行编成块。
func encodePack(rows []repo.PackRow) ([]byte, error) {
	rows = slices.Clone(rows)
	slices.SortFunc(rows, cmpPackRow)
	var base int64
	for i, r := range rows {
		if us := r.FirstAt.UnixMicro(); i == 0 || us < base {
			base = us
		}
	}
	srcIdx := map[string]int{}
	var srcs []netip.Addr
	srcCol := make([]int, len(rows))
	for i, r := range rows {
		j, ok := srcIdx[r.Src]
		if !ok {
			a, err := netip.ParseAddr(r.Src)
			if err != nil {
				return nil, fmt.Errorf("access: 来源地址 %q 解析失败: %w", r.Src, err)
			}
			j = len(srcs)
			srcIdx[r.Src] = j
			srcs = append(srcs, a)
		}
		srcCol[i] = j
	}
	var p []byte
	p = binary.AppendUvarint(p, uint64(len(rows)))
	p = binary.AppendVarint(p, base)
	p = binary.AppendUvarint(p, uint64(len(srcs)))
	for _, a := range srcs {
		if a.Is4() {
			b := a.As4()
			p = append(p, 4)
			p = append(p, b[:]...)
		} else {
			b := a.As16()
			p = append(p, 16)
			p = append(p, b[:]...)
		}
	}
	for _, r := range rows {
		p = binary.AppendUvarint(p, uint64(r.OriginID)) //nolint:gosec // 字典号是序列值，非负
	}
	for _, j := range srcCol {
		p = binary.AppendUvarint(p, uint64(j)) //nolint:gosec // 下标非负
	}
	for _, r := range rows {
		p = binary.AppendUvarint(p, uint64(r.Port)) //nolint:gosec // 0..65535
	}
	for _, r := range rows {
		b := byte(0)
		if r.UDP {
			b = 1
		}
		p = append(p, b)
	}
	for _, r := range rows {
		p = binary.AppendVarint(p, r.Conns)
	}
	for _, r := range rows {
		p = binary.AppendVarint(p, r.Fail)
	}
	for _, r := range rows {
		p = binary.AppendVarint(p, r.FirstAt.UnixMicro()-base)
	}
	for _, r := range rows {
		p = binary.AppendVarint(p, r.LastAt.UnixMicro()-r.FirstAt.UnixMicro())
	}
	for _, r := range rows {
		p = binary.AppendUvarint(p, uint64(len(r.Dst)))
	}
	for _, r := range rows {
		p = append(p, r.Dst...)
	}
	for _, r := range rows {
		if len(r.Minutes)%2 != 0 {
			return nil, errors.New("access: 分钟列表长度不是偶数")
		}
		p = binary.AppendUvarint(p, uint64(len(r.Minutes)/2)) //nolint:gosec // 长度非负
		prev := 0
		for i := 0; i < len(r.Minutes); i += 2 {
			v := int(binary.BigEndian.Uint16(r.Minutes[i:]))
			p = binary.AppendVarint(p, int64(v-prev))
			prev = v
		}
	}
	var buf bytes.Buffer
	buf.WriteByte(packVersion)
	w, err := flate.NewWriter(&buf, flate.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(p); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// packReader 是载荷的顺序读取器：越界、超长一律报损坏。
type packReader struct {
	b   []byte
	err error
}

func (r *packReader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = errPackCorrupt
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *packReader) varint() int64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Varint(r.b)
	if n <= 0 {
		r.err = errPackCorrupt
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *packReader) bytes(n uint64) []byte {
	if r.err != nil {
		return nil
	}
	if n > uint64(len(r.b)) {
		r.err = errPackCorrupt
		return nil
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

// decodePack 把块还原成行（顺序是块里的顺序，调用方自己排序）。
func decodePack(blob []byte) ([]repo.PackRow, error) {
	if len(blob) < 2 || blob[0] != packVersion {
		return nil, errPackCorrupt
	}
	payload, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(blob[1:])), packMaxInflated+1))
	if err != nil || len(payload) > packMaxInflated {
		return nil, errPackCorrupt
	}
	r := &packReader{b: payload}
	n := r.uvarint()
	if n > packMaxRows || n > uint64(len(payload)) {
		return nil, errPackCorrupt
	}
	base := r.varint()
	ns := r.uvarint()
	if ns > uint64(len(payload)) {
		return nil, errPackCorrupt
	}
	srcs := make([]string, 0, ns)
	for range ns {
		kind := r.bytes(1)
		if r.err != nil {
			return nil, r.err
		}
		size := uint64(0)
		switch kind[0] {
		case 4:
			size = 4
		case 16:
			size = 16
		default:
			return nil, errPackCorrupt
		}
		b := r.bytes(size)
		if r.err != nil {
			return nil, r.err
		}
		if size == 4 {
			srcs = append(srcs, netip.AddrFrom4([4]byte(b)).String())
		} else {
			srcs = append(srcs, netip.AddrFrom16([16]byte(b)).String())
		}
	}
	rows := make([]repo.PackRow, n)
	for i := range rows {
		rows[i].OriginID = int64(r.uvarint()) //nolint:gosec // 编码时来自非负 int64
	}
	for i := range rows {
		j := r.uvarint()
		if r.err == nil && j >= uint64(len(srcs)) {
			return nil, errPackCorrupt
		}
		if r.err == nil {
			rows[i].Src = srcs[j]
		}
	}
	for i := range rows {
		rows[i].Port = int(r.uvarint()) //nolint:gosec // 编码时 0..65535
	}
	for i := range rows {
		b := r.bytes(1)
		if r.err == nil {
			rows[i].UDP = b[0] == 1
		}
	}
	for i := range rows {
		rows[i].Conns = r.varint()
	}
	for i := range rows {
		rows[i].Fail = r.varint()
	}
	for i := range rows {
		rows[i].FirstAt = time.UnixMicro(base + r.varint()).UTC()
	}
	for i := range rows {
		rows[i].LastAt = time.UnixMicro(rows[i].FirstAt.UnixMicro() + r.varint()).UTC()
	}
	lens := make([]uint64, n)
	for i := range lens {
		lens[i] = r.uvarint()
	}
	for i := range rows {
		rows[i].Dst = string(r.bytes(lens[i]))
	}
	for i := range rows {
		cnt := r.uvarint()
		if r.err == nil && cnt > uint64(len(r.b)) {
			return nil, errPackCorrupt
		}
		m := make([]byte, 0, cnt*2)
		prev := 0
		for range cnt {
			prev += int(r.varint())
			if prev < 0 || prev > 0xffff {
				return nil, errPackCorrupt
			}
			m = binary.BigEndian.AppendUint16(m, uint16(prev)) //nolint:gosec // 上面已限 0..0xffff
		}
		rows[i].Minutes = m
	}
	if r.err != nil || len(r.b) != 0 {
		return nil, errPackCorrupt
	}
	return rows, nil
}

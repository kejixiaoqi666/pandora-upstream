package service

import (
	"encoding/binary"
	"time"
)

// 一天按 UTC 分成 1440 个分钟格，日汇总里记「哪几分钟有过这条连接」：同一条（账号、来源、目标、端口）
// 一天里重复出现的桶合并成一行，只留活跃的分钟，不留每个桶的明细。入账时先在内存里用位图标，
// 写库时编成升序的分钟序号列表（每个 2 字节）：绝大多数行一天只活跃几分钟，列表比固定 180 字节的位图小一个数量级。
const (
	dayMinutes   = 1440
	bitmapBytes  = dayMinutes / 8
	maxSpanMarks = 10 // 一个桶跨度超过这么多分钟（窗口配得很长）时只标首末两格，免得把中间没有连接的时间也涂上
)

// Spans 是活跃分钟的连续区间（含两端），分钟是 UTC 当天从 0 点起算的序号，0..1439。
type Span struct{ From, To int }

type bitmap [bitmapBytes]byte

func (b *bitmap) set(i int) { b[i/8] |= 0x80 >> (i % 8) }

// markBucket 把一个桶的首末时间覆盖的分钟标进位图；时间落在 day 之外的夹到当天的两端。
func (b *bitmap) markBucket(day string, first, last time.Time) {
	start, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return
	}
	clampMin := func(t time.Time) int {
		return max(0, min(dayMinutes-1, int(t.Sub(start)/time.Minute)))
	}
	f, l := clampMin(first), clampMin(last)
	if l-f+1 > maxSpanMarks {
		b.set(f)
		b.set(l)
		return
	}
	for i := f; i <= l; i++ {
		b.set(i)
	}
}

// list 是存进库的写法：标过的分钟序号升序排列，每个是大端 uint16。库里的 access_minutes_union 按同一写法合并两份。
func (b *bitmap) list() []byte {
	out := make([]byte, 0, 16)
	for i := range dayMinutes {
		if b[i/8]&(0x80>>(i%8)) != 0 {
			out = binary.BigEndian.AppendUint16(out, uint16(i)) //nolint:gosec // i < 1440
		}
	}
	return out
}

// SpansFromMinutes 把库里的分钟序号列表整理成连续区间；长度不是偶数、序号越界或不是严格升序返回空，空列表也返回空。
func SpansFromMinutes(list []byte) []Span {
	if len(list)%2 != 0 {
		return nil
	}
	var out []Span
	prev := -1
	for i := 0; i < len(list); i += 2 {
		m := int(binary.BigEndian.Uint16(list[i:]))
		if m >= dayMinutes || m <= prev {
			return nil
		}
		if n := len(out); n > 0 && out[n-1].To+1 == m {
			out[n-1].To = m
		} else {
			out = append(out, Span{From: m, To: m})
		}
		prev = m
	}
	return out
}

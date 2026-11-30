package service

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/access/repo"
)

func randMinutes(r *rand.Rand) []byte {
	var out []byte
	m := r.IntN(300)
	for range r.IntN(6) {
		out = binary.BigEndian.AppendUint16(out, uint16(m)) //nolint:gosec // 测试值
		m += 1 + r.IntN(200)
		if m > 1439 {
			break
		}
	}
	return out
}

func randPackRows(r *rand.Rand, n int) []repo.PackRow {
	base := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	srcs := []string{"203.0.113.9", "198.51.100.7", "2001:db8:1:2::5", "::ffff:192.0.2.1", "0.0.0.0"}
	dsts := []string{"example.com", "cdn-%d.example.net", "198.51.100.%d", "测试.例子.中国", "a\nb", ""}
	seen := map[packKey]bool{}
	var rows []repo.PackRow
	for len(rows) < n {
		dst := dsts[r.IntN(len(dsts))]
		if strings.Contains(dst, "%d") {
			dst = fmt.Sprintf(dst, r.IntN(500))
		}
		first := base.Add(time.Duration(r.Int64N(int64(24 * time.Hour)))).Add(-time.Duration(r.IntN(3)) * time.Hour).Truncate(time.Microsecond)
		row := repo.PackRow{
			OriginID: int64(1 + r.IntN(5)), Src: srcs[r.IntN(len(srcs))], Dst: dst, Port: []int{0, 53, 443, 65535}[r.IntN(4)], UDP: r.IntN(2) == 0,
			Conns: 1 + r.Int64N(1<<40), Fail: r.Int64N(5), FirstAt: first, LastAt: first.Add(time.Duration(r.IntN(3600)) * time.Second), Minutes: randMinutes(r),
		}
		if k := keyOf(row); !seen[k] {
			seen[k] = true
			rows = append(rows, row)
		}
	}
	return rows
}

// 打包块无损：编码再解码，每个字段（含微秒时间、空分钟、IPv6、含换行与中文的目标）原样还原。
func TestPackRoundTrip(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, n := range []int{1, 2, 50, 3000} {
		rows := randPackRows(r, n)
		blob, err := encodePack(rows)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodePack(blob)
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Clone(rows)
		slices.SortFunc(want, cmpPackRow)
		if len(got) != len(want) {
			t.Fatalf("n=%d: 行数 %d，应为 %d", n, len(got), len(want))
		}
		for i := range want {
			g, w := got[i], want[i]
			if len(w.Minutes) == 0 {
				w.Minutes = []byte{}
			}
			if !reflect.DeepEqual(g, w) {
				t.Fatalf("n=%d 第 %d 行不一致:\n得 %+v\n要 %+v", n, i, g, w)
			}
		}
	}
}

// 坏块返回错误、不崩：空、截断、未知版本、乱翻字节。
func TestPackDecodeCorrupt(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	blob, err := encodePack(randPackRows(r, 200))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodePack(nil); err == nil {
		t.Fatal("空块应报错")
	}
	bad := slices.Clone(blob)
	bad[0] = 99
	if _, err := decodePack(bad); err == nil {
		t.Fatal("未知版本应报错")
	}
	if _, err := decodePack(blob[:len(blob)/2]); err == nil {
		t.Fatal("截断的块应报错")
	}
	for range 200 {
		b := slices.Clone(blob)
		b[1+r.IntN(len(b)-1)] ^= byte(1 + r.IntN(255))
		_, _ = decodePack(b) // 只要不 panic；块没有校验和，偶尔仍能解出，由打包时的行数核对与读出时的比对兜住
	}
}

// 合并：同键相加、首末取极值、分钟并集；不同键各自保留。
func TestMergePack(t *testing.T) {
	t0 := time.Date(2026, 11, 10, 1, 0, 0, 0, time.UTC)
	mins := func(v ...uint16) []byte {
		var b []byte
		for _, x := range v {
			b = binary.BigEndian.AppendUint16(b, x)
		}
		return b
	}
	a := []repo.PackRow{{OriginID: 1, Src: "203.0.113.9", Dst: "a.test", Port: 443, Conns: 2, Fail: 1, FirstAt: t0, LastAt: t0.Add(time.Hour), Minutes: mins(60, 61)}}
	b := []repo.PackRow{
		{OriginID: 1, Src: "203.0.113.9", Dst: "a.test", Port: 443, Conns: 3, Fail: 0, FirstAt: t0.Add(-time.Hour), LastAt: t0.Add(30 * time.Minute), Minutes: mins(5, 61, 90)},
		{OriginID: 1, Src: "203.0.113.9", Dst: "b.test", Port: 443, Conns: 1, FirstAt: t0, LastAt: t0},
	}
	got := mergePack(a, b)
	if len(got) != 2 {
		t.Fatalf("应 2 行，得 %d", len(got))
	}
	m := got[0]
	if m.Conns != 5 || m.Fail != 1 || !m.FirstAt.Equal(t0.Add(-time.Hour)) || !m.LastAt.Equal(t0.Add(time.Hour)) || !bytes.Equal(m.Minutes, mins(5, 60, 61, 90)) {
		t.Fatalf("合并结果不对: %+v", m)
	}
}

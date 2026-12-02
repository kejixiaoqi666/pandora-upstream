package defrules

import (
	"fmt"
	"net/netip"
	"runtime"
	"testing"
	"time"
)

// benchEntries 造 n 条规则：九成 /32、一成 /24，地址落在 100.64.0.0/10 里（虚构，不撞真实网段）。
func benchEntries(n int, deadline time.Time) []Entry {
	out := make([]Entry, 0, n)
	for i := 0; i < n; i++ {
		v := uint32(0x64400000) + uint32(i)*7
		a := netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
		bits := 32
		if i%10 == 0 {
			bits = 24
		}
		out = append(out, Entry{ID: uint64(i + 1), Level: LevelTemp, Prefix: netip.PrefixFrom(a, bits), Deadline: deadline})
	}
	return out
}

// DEF-804：规则匹配是每条新连接都要走的热路径。1259 是线上规则包的实际条数，10 万是放大 80 倍的上限估计。
func BenchmarkSetLookup(b *testing.B) {
	now := time.Now()
	for _, n := range []int{1259, 100_000} {
		s := Compile(benchEntries(n, now.Add(time.Hour)))
		hit := netip.MustParseAddr("100.64.0.7")
		miss := netip.MustParseAddr("198.51.100.9")
		for _, c := range []struct {
			name string
			a    netip.Addr
		}{{"hit", hit}, {"miss", miss}} {
			b.Run(fmt.Sprintf("rules=%d/%s", n, c.name), func(b *testing.B) {
				b.ReportAllocs()
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						s.Lookup(c.a, now)
					}
				})
			})
		}
	}
}

// TestSetMemoryBudget 记录匹配表每条规则占多少堆（DEF-804 内存预算），并给一个宽松上界防退化。
func TestSetMemoryBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("内存测量要 GC，-short 跳过")
	}
	const n = 100_000
	entries := benchEntries(n, time.Now().Add(time.Hour))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	s := Compile(entries)
	runtime.GC()
	runtime.ReadMemStats(&after)
	per := (float64(after.HeapAlloc) - float64(before.HeapAlloc)) / n
	t.Logf("匹配表 %d 条规则，每条约 %.0f 字节堆", s.Len(), per)
	if per > 256 {
		t.Fatalf("每条规则 %.0f 字节，超过预算 256", per)
	}
	runtime.KeepAlive(s)
	runtime.KeepAlive(entries)
}

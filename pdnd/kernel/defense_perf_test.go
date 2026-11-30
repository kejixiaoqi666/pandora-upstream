package kernel

import (
	"net"
	"runtime"
	"testing"
	"time"
)

// DEF-804：来源引擎在每条新连接上的开销与内存预算。地址都在 100.64.0.0/10（虚构，不在 never-block 里）。

func perfAddrs(n int) []net.Addr {
	out := make([]net.Addr, n)
	for i := range out {
		v := uint32(0x64400000) + uint32(i)
		out[i] = &net.TCPAddr{IP: net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)), Port: 40000}
	}
	return out
}

func perfGuard(tb testing.TB) *sourceGuard {
	tb.Helper()
	g := newSourceGuard(time.Now)
	prevGuard, prevCfg := defaultSourceGuard, CurrentDefenseConfig()
	SetDefenseConfig(DefaultDefenseConfig())
	defaultSourceGuard = g
	tb.Cleanup(func() { defaultSourceGuard = prevGuard; SetDefenseConfig(*prevCfg) })
	return g
}

// 每次换一个没见过的来源（地址数是表容量的 4 倍），覆盖「新建条目 + 表满淘汰」这条最贵的路径。
func BenchmarkSourceGuardNewSourceHandshake(b *testing.B) {
	g := perfGuard(b)
	addrs := perfAddrs(4 * sourceGuardMaxEntries)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var s guardSlot
		if g.acquireHandshake(addrs[i%len(addrs)], &s) {
			s.release()
		}
	}
}

// 认证失败信号（扫描、探测最常见的那一路）打在轮换来源上。
func BenchmarkSourceGuardNoteFail(b *testing.B) {
	g := perfGuard(b)
	addrs := perfAddrs(4 * sourceGuardMaxEntries)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g.noteFail(addrs[i%len(addrs)])
	}
}

// TestSourceGuardMemoryBudget 把表填满（缺省上限 65536 个来源），记录总堆与每来源字节数，并给宽松上界防退化。
func TestSourceGuardMemoryBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("内存测量要 GC，-short 跳过")
	}
	addrs := perfAddrs(sourceGuardMaxEntries)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	g := perfGuard(t)
	for _, a := range addrs {
		g.noteFail(a)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	total := float64(after.HeapAlloc) - float64(before.HeapAlloc)
	per := total / float64(len(addrs))
	t.Logf("来源表 %d 个来源：堆 %.1f MiB，每来源约 %.0f 字节", len(addrs), total/(1<<20), per)
	if total > 64<<20 {
		t.Fatalf("来源表满载占 %.1f MiB，超过预算 64 MiB", total/(1<<20))
	}
	runtime.KeepAlive(g)
	runtime.KeepAlive(addrs)
}

//go:build profile

package node

import (
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

// TestProfileDefenseWireSize 量防御上报的线格式：一个典型桶、一份统计各占多少字节，各字段占多少，
// 以及「来源改 4 / 8 字节二进制」「统计只在变化时带」各能省多少（A5 线格式瘦身的依据）。
// 只打印，不断言：go test -tags profile -run TestProfileDefenseWireSize -v ./node
func TestProfileDefenseWireSize(t *testing.T) {
	const windowStart = int64(1_762_650_000_000) // 2025-11 前后的毫秒时间戳，varint 6 字节
	full := &nodev1.DefenseBucket{
		Source:              "203.0.113.147",
		Scenario:            nodev1.DefenseScenario_DEFENSE_SCENARIO_REALITY_REJECT,
		Count:               37,
		FirstUnixMs:         windowStart + 1_200,
		LastUnixMs:          windowStart + 58_900,
		Inbound:             "0199a4c2-7b1e-7d3a-9f00-3c5e8a1b2d4f", // 节点 id 是 uuidv7 字符串
		Level:               1,
		Authenticated:       false,
		PortPairs:           36,
		PortSame:            0,
		PortSeq:             2,
		Detail:              1,
		DistinctCredentials: 0,
	}
	v6 := proto.Clone(full).(*nodev1.DefenseBucket)
	v6.Source = "2001:db8:4a2:1c00::"

	size := func(m proto.Message) int { return proto.Size(m) }
	t.Logf("桶（IPv4 来源）%d 字节；桶（IPv6 /64 来源）%d 字节", size(full), size(v6))

	type part struct {
		name string
		zero func(*nodev1.DefenseBucket)
	}
	parts := []part{
		{"source", func(b *nodev1.DefenseBucket) { b.Source = "" }},
		{"inbound", func(b *nodev1.DefenseBucket) { b.Inbound = "" }},
		{"first+last 时间", func(b *nodev1.DefenseBucket) { b.FirstUnixMs, b.LastUnixMs = 0, 0 }},
		{"端口摘要三项", func(b *nodev1.DefenseBucket) { b.PortPairs, b.PortSame, b.PortSeq = 0, 0, 0 }},
		{"scenario+count+level+detail", func(b *nodev1.DefenseBucket) { b.Scenario, b.Count, b.Level, b.Detail = 0, 0, 0, 0 }},
	}
	for _, p := range parts {
		c := proto.Clone(full).(*nodev1.DefenseBucket)
		p.zero(c)
		t.Logf("  %-28s %3d 字节", p.name, size(full)-size(c))
	}
	// 「来源改二进制」：IPv4 4 字节、IPv6 /64 8 字节，同样是长度前缀字段，字段头 1 + 长度 1 不变。
	t.Logf("  来源改二进制可省：IPv4 %d 字节/桶，IPv6 %d 字节/桶", len(full.Source)-4, len(v6.Source)-8)
	t.Logf("  入站改 16 字节 uuid 可省：%d 字节/桶", len(full.Inbound)-16)

	stats := &nodev1.DefenseStats{
		ThrottledHandshakes: 18_422, RefusedFallbacks: 3_107, Tarpitted: 0, UdpObserved: 241_880,
		WouldDegrade: 0, WouldTarpit: 1_204, DegradedEvents: 512, TrackedSources: 1_906,
		Mode: "enforce", Panics: 0, Tripped: false,
		EffectiveLevels:         "L2=enforce,L3=monitor,L4=monitor,L5=monitor",
		AppliedSettingsRevision: 14,
		AppliedRulesSeq:         88_413, RulesActive: 37, RulesRejected: 0, BreakerTrips: 0,
		RuleDrops: 2_215, WouldRuleDrop: 0, GreyApplied: 0, WouldGrey: 0,
		KernelFw: "ok", KernelFwScanFlags: 64,
	}
	rep := &nodev1.DefenseReport{
		BootId: "9f2c4e1a7b3d5e60", BatchSeq: 12_345,
		WindowStartUnixMs: windowStart, WindowEndUnixMs: windowStart + 60_000,
		Stats: stats,
	}
	empty := proto.Clone(rep).(*nodev1.DefenseReport)
	empty.Stats = nil
	t.Logf("统计 %d 字节（其中 effective_levels %d）；不带桶的报告外壳 %d 字节、带统计 %d 字节",
		size(stats), len(stats.EffectiveLevels)+2, size(empty), size(rep))

	// 折算：上报节拍 60 秒，有桶的每一拍都带一份统计；没事时 5 分钟一份。
	perDayFull := 1440 * size(rep)
	perDayIdle := 288 * size(rep)
	t.Logf("每台每天只算外壳 + 统计：一直有桶 %d KB，空闲 %d KB", perDayFull/1024, perDayIdle/1024)
	for _, n := range []int{10, 100, 2000} {
		r := proto.Clone(rep).(*nodev1.DefenseReport)
		for i := 0; i < n; i++ {
			r.Buckets = append(r.Buckets, proto.Clone(full).(*nodev1.DefenseBucket))
		}
		srcSave := n * (len(full.Source) - 4)
		t.Logf("一份 %4d 桶的报告 %7d 字节：统计占 %.1f%%，来源改二进制省 %.1f%%",
			n, size(r), 100*float64(size(stats))/float64(size(r)), 100*float64(srcSave)/float64(size(r)))
	}
}

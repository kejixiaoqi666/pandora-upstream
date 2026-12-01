package kernel

import (
	"fmt"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func findBucket(w core.DefenseWindow, src string, sc Scenario, inbound string) *core.DefenseBucket {
	for i := range w.Buckets {
		b := &w.Buckets[i]
		if b.Source == src && b.Scenario == uint8(sc) && b.Inbound == inbound {
			return b
		}
	}
	return nil
}

// 窗口聚合：同一 (来源, 场景, 入站) 累加成一个桶；第一次取数只登记；取走后窗口清零。
func TestDefenseWindowAggregates(t *testing.T) {
	g, clk := newTestGuard(t)
	first := g.drainWindow("panel-a", clk.now())
	if len(first.Buckets) != 0 {
		t.Fatalf("第一次取数只登记，实际带了 %d 个桶", len(first.Buckets))
	}
	for i := 0; i < 5; i++ {
		g.signal(tcpAddr("198.51.100.7"), ScenarioAuthFail, "in-1")
		clk.advance(time.Second)
	}
	g.signal(tcpAddr("198.51.100.7"), ScenarioTLSGarbage, "in-1")
	g.signal(tcpAddr("198.51.100.8"), ScenarioAuthFail, "in-2")
	w := g.drainWindow("panel-a", clk.now())
	if b := findBucket(w, "198.51.100.7", ScenarioAuthFail, "in-1"); b == nil || b.Count != 5 || b.Authenticated || b.ObserveOnly {
		t.Fatalf("auth_fail 桶不对：%+v", b)
	} else if !b.Last.After(b.First) {
		t.Fatalf("first/last 时间不对：%v %v", b.First, b.Last)
	}
	if b := findBucket(w, "198.51.100.7", ScenarioTLSGarbage, "in-1"); b == nil || b.Count != 1 {
		t.Fatalf("tls_garbage 桶不对：%+v", b)
	}
	if b := findBucket(w, "198.51.100.8", ScenarioAuthFail, "in-2"); b == nil || b.Count != 1 {
		t.Fatalf("另一个来源的桶不对：%+v", b)
	}
	if w.Stats.Mode != "enforce" || w.Stats.TrackedSources != 2 {
		t.Fatalf("统计不对：%+v", w.Stats)
	}
	if again := g.drainWindow("panel-a", clk.now()); len(again.Buckets) != 0 {
		t.Fatalf("取走后窗口应清零，实际 %d 个桶", len(again.Buckets))
	}
}

// 多个取数方（一个进程接多个面板）各取各的，互不抢数据。
func TestDefenseWindowConsumersAreIndependent(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("a", clk.now())
	g.drainWindow("b", clk.now())
	g.signal(tcpAddr("198.51.100.9"), ScenarioAuthFail, "in")
	if w := g.drainWindow("a", clk.now()); findBucket(w, "198.51.100.9", ScenarioAuthFail, "in") == nil {
		t.Fatal("a 应取到")
	}
	if w := g.drainWindow("b", clk.now()); findBucket(w, "198.51.100.9", ScenarioAuthFail, "in") == nil {
		t.Fatal("a 取过之后 b 仍应取到自己的一份")
	}
	g.agg.forget("a")
	g.signal(tcpAddr("198.51.100.9"), ScenarioAuthFail, "in")
	if g.agg.n.Load() != 1 {
		t.Fatalf("forget 后应剩 1 个取数方，实际 %d", g.agg.n.Load())
	}
}

// 没有取数方时记录什么都不做（热路径不付出代价）。
func TestDefenseWindowNoConsumerNoCost(t *testing.T) {
	g, _ := newTestGuard(t)
	g.signal(tcpAddr("198.51.100.10"), ScenarioAuthFail, "in")
	if len(g.agg.consumers) != 0 {
		t.Fatal("没有取数方时不该建任何窗口")
	}
}

// 桶数有上限：满了新桶被丢弃并计数，已有的桶照常累加；取数方数量也有上限。
func TestDefenseWindowBounded(t *testing.T) {
	g, clk := newTestGuard(t, func(c *DefenseConfig) { c.MaxSources = 1 << 20 })
	g.drainWindow("a", clk.now())
	for i := 0; i < defenseMaxBuckets+500; i++ {
		g.signal(tcpAddr(fmt.Sprintf("10.%d.%d.1", i>>8, i&255)), ScenarioAuthFail, "in")
	}
	g.signal(tcpAddr("10.0.0.1"), ScenarioAuthFail, "in")
	w := g.drainWindow("a", clk.now())
	if len(w.Buckets) != defenseMaxBuckets {
		t.Fatalf("桶数应封顶 %d，实际 %d", defenseMaxBuckets, len(w.Buckets))
	}
	if w.Dropped != 500 {
		t.Fatalf("应丢弃 500 个新桶，实际 %d", w.Dropped)
	}
	if b := findBucket(w, "10.0.0.1", ScenarioAuthFail, "in"); b == nil || b.Count != 2 {
		t.Fatalf("已有的桶满了之后仍应累加：%+v", b)
	}
	for i := 0; i < defenseMaxConsumers+3; i++ {
		g.drainWindow(fmt.Sprintf("c%d", i), clk.now())
	}
	if n := g.agg.n.Load(); n > defenseMaxConsumers {
		t.Fatalf("取数方应封顶 %d，实际 %d", defenseMaxConsumers, n)
	}
}

// 级别与认证状态随信号带出；UDP 来源标成只观察，不进来源表。
func TestDefenseWindowCarriesLevelAuthAndUDP(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("a", clk.now())
	for i := 0; i < 35; i++ {
		g.signal(tcpAddr("198.51.100.20"), ScenarioAuthFail, "in")
	}
	g.markGood("198.51.100.21")
	g.signal(tcpAddr("198.51.100.21"), ScenarioAuthFail, "in")
	g.signal(&net.UDPAddr{IP: net.ParseIP("198.51.100.22"), Port: 9000}, ScenarioAuthFail, "tuic")
	w := g.drainWindow("a", clk.now())
	if b := findBucket(w, "198.51.100.20", ScenarioAuthFail, "in"); b == nil || b.Level < 2 {
		t.Fatalf("应带出 L2 以上的级别：%+v", b)
	}
	if b := findBucket(w, "198.51.100.21", ScenarioAuthFail, "in"); b == nil || !b.Authenticated || b.Level != 0 {
		t.Fatalf("认证过的来源应标记且级别为 0：%+v", b)
	}
	if b := findBucket(w, "198.51.100.22", ScenarioAuthFail, "tuic"); b == nil || !b.ObserveOnly || b.Level != 0 {
		t.Fatalf("UDP 来源应标记只观察：%+v", b)
	}
}

// 多入站失败派生出的 multi_port 信号也进窗口。
func TestDefenseWindowIncludesMultiPort(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("a", clk.now())
	for _, tag := range []string{"in-a", "in-b", "in-c"} {
		g.signal(tcpAddr("198.51.100.30"), ScenarioTLSGarbage, tag)
	}
	w := g.drainWindow("a", clk.now())
	if b := findBucket(w, "198.51.100.30", ScenarioMultiPort, ""); b == nil || b.Count != 1 {
		t.Fatalf("三个入站失败应产生 multi_port 桶：%+v", w.Buckets)
	}
}

// 防御层关闭时不记录。
func TestDefenseWindowOffRecordsNothing(t *testing.T) {
	g, clk := newTestGuard(t, func(c *DefenseConfig) { c.Master = DefenseOff })
	g.drainWindow("a", clk.now())
	g.signal(tcpAddr("198.51.100.40"), ScenarioAuthFail, "in")
	if w := g.drainWindow("a", clk.now()); len(w.Buckets) != 0 {
		t.Fatalf("总开关 off 时不该记录，实际 %d 个桶", len(w.Buckets))
	}
}

// 报告里不含用户标识：桶的字段只能是下面这张白名单（加字段要先过隐私评审，DESIGN I9）。
// 2026-11-09 加的三个：Detail 是场景子原因编号；DistinctCredentials 只是不同凭据的个数（凭据哈希不出节点）；
// Infrastructure 是本机配置里的网段标记。都不含用户标识。
func TestDefenseBucketFieldsAreWhitelisted(t *testing.T) {
	allowed := map[string]bool{"Source": true, "Scenario": true, "Count": true, "First": true, "Last": true,
		"Inbound": true, "Level": true, "Authenticated": true, "ObserveOnly": true,
		"PortPairs": true, "PortSame": true, "PortSeq": true,
		"Detail": true, "DistinctCredentials": true, "Infrastructure": true}
	typ := reflect.TypeOf(core.DefenseBucket{})
	for i := 0; i < typ.NumField(); i++ {
		if name := typ.Field(i).Name; !allowed[name] {
			t.Errorf("DefenseBucket 出现白名单之外的字段 %s", name)
		}
	}
}

// 场景计数是测试等信号的栅栏：计数可见时，这条信号必须已经进了上报窗口与来源分数。
// 拿住窗口的锁让信号卡在记窗口那一步，期间计数不许动；放开后计数加一、窗口里有这条。
func TestSignalCountPublishedAfterEffects(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("a", clk.now())
	before := ScenarioCounts()[ScenarioAuthFail]
	g.agg.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.signalEx(tcpAddr("203.0.113.9"), ScenarioAuthFail, "in", signalExtra{})
	}()
	time.Sleep(200 * time.Millisecond)
	early := ScenarioCounts()[ScenarioAuthFail] - before
	g.agg.mu.Unlock()
	<-done
	if early != 0 {
		t.Fatalf("信号还没进窗口，计数已经加了 %d", early)
	}
	if got := ScenarioCounts()[ScenarioAuthFail] - before; got < 1 {
		t.Fatalf("信号处理完后计数应至少加 1，实际 %d", got)
	}
	if b := findBucket(g.drainWindow("a", clk.now()), "203.0.113.9", ScenarioAuthFail, "in"); b == nil || b.Count != 1 {
		t.Fatalf("窗口里应有这条信号：%+v", b)
	}
}

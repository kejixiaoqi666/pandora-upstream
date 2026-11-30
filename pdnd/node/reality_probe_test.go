package node

import (
	"context"
	"sync"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// fakeRealityProbe 记下每次自测的目标；gate 非 nil 时每次自测要等 gate 放行一次。
type fakeRealityProbe struct {
	mu    sync.Mutex
	calls []realityKey
	gate  chan struct{}
	res   RealityProbeResult
}

func (f *fakeRealityProbe) probe(ctx context.Context, dest, sni string) RealityProbeResult {
	f.mu.Lock()
	f.calls = append(f.calls, realityKey{dest: dest, sni: sni})
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}
	return f.res
}

func (f *fakeRealityProbe) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// realityDoc 是一个 REALITY 入站的配置文档。
func realityDoc(port int, dest, sni string) map[string]any {
	return map[string]any{"server_port": port, "security": "reality", "dest": dest, "server_names": []any{sni}}
}

// drainReality 等 n 个自测结果并交给主循环处理。
func drainReality(t *testing.T, ts *testServer, n int) {
	t.Helper()
	for range n {
		select {
		case out := <-ts.reality.done:
			ts.onRealityDone(out)
		case <-time.After(5 * time.Second):
			t.Fatalf("等不到自测结果")
		}
	}
}

func heartbeatNode(t *testing.T, hb *nodev1.Heartbeat, id string) *nodev1.NodeRuntime {
	t.Helper()
	for _, rt := range hb.GetNodes() {
		if rt.GetNodeId() == id {
			return rt
		}
	}
	t.Fatalf("心跳里没有节点 %s", id)
	return nil
}

func TestRealityProbeDedupAndHeartbeat(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	fake := &fakeRealityProbe{res: RealityProbeResult{TLS13: true, HybridOnlyOK: true, SelectedGroup: 4588, H2: true, Handshake: 123 * time.Millisecond}}
	ts.reality = newRealityProber(fake.probe)
	ts.welcome()
	ts.config(
		nodeConfig(t, "a", "vless", realityDoc(1001, "t1.example:443", "s1.example")),
		nodeConfig(t, "b", "trojan", realityDoc(1002, "t1.example:443", "s1.example")),
		nodeConfig(t, "c", "vless", realityDoc(1003, "t2.example:443", "s2.example")),
		portConfig(t, "d", "vless", 1004),
	)

	// 心跳在测过之前不带结果
	ts.sendHeartbeat()
	if rt := heartbeatNode(t, ts.link.lastHeartbeat(), "a"); rt.GetRealityTarget() != nil {
		t.Fatalf("测过之前就带了结果: %v", rt.GetRealityTarget())
	}

	ts.housekeeping()
	drainReality(t, ts, 2)
	if got := fake.count(); got != 2 {
		t.Fatalf("同一 (dest, SNI) 只测一份：期望 2 次，实际 %d 次 %v", got, fake.calls)
	}

	ts.sendHeartbeat()
	hb := ts.link.lastHeartbeat()
	for _, id := range []string{"a", "b", "c"} {
		st := heartbeatNode(t, hb, id).GetRealityTarget()
		if st == nil || !st.GetTls13() || !st.GetHybridOnlyOk() || st.GetSelectedGroup() != 4588 || !st.GetH2() ||
			st.GetHandshakeMs() != 123 || st.GetErrorCode() != "" || st.GetCheckedAtUnix() != ts.clock.now().Unix() {
			t.Fatalf("节点 %s 的自测结果不对: %v", id, st)
		}
	}
	if st := heartbeatNode(t, hb, "d").GetRealityTarget(); st != nil {
		t.Fatalf("不是 REALITY 的入站不该带结果: %v", st)
	}

	// 没到 6 小时不重测
	ts.clock.advance(realityProbeInterval * 8 / 10)
	ts.housekeeping()
	if got := fake.count(); got != 2 {
		t.Fatalf("没到点就重测了：%d 次", got)
	}
	// 过了 6 小时 +10% 一定重测
	ts.clock.advance(realityProbeInterval * 4 / 10)
	ts.housekeeping()
	drainReality(t, ts, 2)
	if got := fake.count(); got != 4 {
		t.Fatalf("到点应重测两份：%d 次", got)
	}
}

func TestRealityProbeConcurrencyCap(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	fake := &fakeRealityProbe{gate: make(chan struct{})}
	ts.reality = newRealityProber(fake.probe)
	var cfgs []*nodev1.NodeConfig
	for i := range 6 {
		id := string(rune('a' + i))
		cfgs = append(cfgs, nodeConfig(t, id, "vless", realityDoc(2000+i, id+".example:443", id+".sni")))
	}
	ts.config(cfgs...)

	ts.housekeeping()
	waitFor(t, func() bool { return fake.count() == realityProbeConcurrency })
	ts.housekeeping()
	time.Sleep(50 * time.Millisecond)
	if got := fake.count(); got != realityProbeConcurrency {
		t.Fatalf("同时在测的不该超过 %d：%d", realityProbeConcurrency, got)
	}
	// 按节点顺序先测前 4 个（各自的 goroutine 谁先跑不定，按集合比）
	fake.mu.Lock()
	started := map[string]bool{}
	for _, key := range fake.calls {
		started[key.dest] = true
	}
	fake.mu.Unlock()
	for _, id := range []string{"a", "b", "c", "d"} {
		if !started[id+".example:443"] {
			t.Fatalf("先测的应是前 4 个节点，实际 %v", started)
		}
	}

	fake.gate <- struct{}{}
	drainReality(t, ts, 1)
	ts.housekeeping()
	waitFor(t, func() bool { return fake.count() == realityProbeConcurrency+1 })
	close(fake.gate)
	drainReality(t, ts, realityProbeConcurrency)
	ts.housekeeping()
	drainReality(t, ts, 1)
	if got := fake.count(); got != 6 {
		t.Fatalf("六个目标都该测到：%d", got)
	}
}

func TestRealityProbeDropsResultOfRemovedTarget(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	fake := &fakeRealityProbe{gate: make(chan struct{}), res: RealityProbeResult{ErrorCode: realityErrTimeout}}
	ts.reality = newRealityProber(fake.probe)
	ts.welcome()
	ts.config(nodeConfig(t, "a", "vless", realityDoc(3001, "old.example:443", "old.example")))
	ts.housekeeping()
	waitFor(t, func() bool { return fake.count() == 1 })

	// 测的过程中入站换了目标站：旧目标的结果到了也不记
	ts.config(nodeConfig(t, "a", "vless", realityDoc(3001, "new.example:443", "new.example")))
	ts.housekeeping()
	waitFor(t, func() bool { return fake.count() == 2 })
	close(fake.gate)
	drainReality(t, ts, 2)
	if _, ok := ts.reality.last[realityKey{dest: "old.example:443", sni: "old.example"}]; ok {
		t.Fatalf("不再用的目标的结果不该留下")
	}
	ts.sendHeartbeat()
	st := heartbeatNode(t, ts.link.lastHeartbeat(), "a").GetRealityTarget()
	if st == nil || st.GetErrorCode() != realityErrTimeout {
		t.Fatalf("新目标的结果应上报: %v", st)
	}
}

// waitFor 等条件成立（至多 5 秒）。
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等不到条件成立")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

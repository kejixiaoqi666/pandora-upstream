package node

import (
	"runtime"
	"testing"

	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/upgrade"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

func TestPreflightFirstHeartbeatAndReconnect(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	ts.metric = func() *nodev1.HostMetrics {
		return &nodev1.HostMetrics{MemTotalBytes: 128 << 20, DiskTotalBytes: 256 << 20}
	}
	draining := true
	ts.upgrader = &upgrade.Agent{Dir: t.TempDir(), BinPath: t.TempDir() + "/node", Draining: func() bool { return draining }}
	ts.handleEvent(panel.Event{Kind: panel.EventWelcome, Welcome: &nodev1.Welcome{Features: []string{panel.FeatureUpgrade, panel.FeatureUpgradePreflight}}})
	p := ts.link.lastHeartbeat().GetUpgradePreflight()
	if p.GetProcess() != "draining" || p.GetBackup() != "missing" || p.AutoUpgradeReady == nil || p.GetAutoUpgradeReady() {
		t.Fatalf("首拍未带自检：%v", p)
	}
	ts.housekeeping()
	draining = false
	ts.housekeeping()
	ts.housekeeping()
	p = ts.link.lastHeartbeat().GetUpgradePreflight()
	if len(ts.link.heartbeats) != 2 || p.GetProcess() != "clear" || !p.GetAutoUpgradeReady() {
		t.Fatalf("排空结束应主动补一拍：%v", ts.link.heartbeats)
	}
	for _, busy := range []func(*nodev1.HostMetrics){
		func(m *nodev1.HostMetrics) { m.CpuBp = 8000 },
		func(m *nodev1.HostMetrics) { m.Load1Cp = uint32(runtime.NumCPU()) * 100 },
		func(m *nodev1.HostMetrics) { m.MemUsedBytes = 1 },
		func(m *nodev1.HostMetrics) { m.DiskUsedBytes = 1 },
		func(m *nodev1.HostMetrics) { m.DiskUsedBytes = m.DiskTotalBytes + 1 },
		func(m *nodev1.HostMetrics) { m.Partial = true },
	} {
		m := ts.metric()
		busy(m)
		if autoUpgradeReady(m, "clear") {
			t.Fatalf("应暂缓：%v", m)
		}
	}
	ts.disconnect()
	welcomeUpgradeV1(ts, nil)
	if ts.link.lastHeartbeat().GetUpgradePreflight() != nil {
		t.Fatal("旧面板不应收到上条流的自检")
	}
}

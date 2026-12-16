package node

import (
	"testing"

	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/upgrade"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

func TestPreflightFirstHeartbeatAndReconnect(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	draining := true
	ts.upgrader = &upgrade.Agent{Dir: t.TempDir(), BinPath: t.TempDir() + "/node", Draining: func() bool { return draining }}
	ts.handleEvent(panel.Event{Kind: panel.EventWelcome, Welcome: &nodev1.Welcome{Features: []string{panel.FeatureUpgrade, panel.FeatureUpgradePreflight}}})
	p := ts.link.lastHeartbeat().GetUpgradePreflight()
	if p.GetProcess() != "draining" || p.GetBackup() != "missing" {
		t.Fatalf("首拍未带自检：%v", p)
	}
	ts.housekeeping()
	draining = false
	ts.housekeeping()
	ts.housekeeping()
	if len(ts.link.heartbeats) != 2 || ts.link.lastHeartbeat().GetUpgradePreflight().GetProcess() != "clear" {
		t.Fatalf("排空结束应主动补一拍：%v", ts.link.heartbeats)
	}
	ts.disconnect()
	welcomeUpgradeV1(ts, nil)
	if ts.link.lastHeartbeat().GetUpgradePreflight() != nil {
		t.Fatal("旧面板不应收到上条流的自检")
	}
}

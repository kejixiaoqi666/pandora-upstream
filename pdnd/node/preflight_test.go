package node

import (
	"testing"

	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/upgrade"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

func TestPreflightFirstHeartbeatAndReconnect(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), "")
	ts.upgrader = &upgrade.Agent{Dir: t.TempDir(), BinPath: t.TempDir() + "/node", Draining: func() bool { return true }}
	ts.handleEvent(panel.Event{Kind: panel.EventWelcome, Welcome: &nodev1.Welcome{Features: []string{panel.FeatureUpgrade, panel.FeatureUpgradePreflight}}})
	p := ts.link.lastHeartbeat().GetUpgradePreflight()
	if p.GetProcess() != "draining" || p.GetBackup() != "missing" {
		t.Fatalf("首拍未带自检：%v", p)
	}
	ts.disconnect()
	welcomeUpgradeV1(ts, nil)
	if ts.link.lastHeartbeat().GetUpgradePreflight() != nil {
		t.Fatal("旧面板不应收到上条流的自检")
	}
}

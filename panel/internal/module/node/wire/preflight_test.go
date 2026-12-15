package wire

import (
	"strings"
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

func TestHeartbeatPreflightBounded(t *testing.T) {
	h := &nodev1.Heartbeat{UpgradePreflight: &nodev1.UpgradePreflight{Process: "draining", Backup: "present", PreviousSha256: strings.Repeat("a", 64), RemainingSec: 20}}
	if r := HeartbeatFromProto(h).Preflight; r.Process != "draining" || r.Backup != "present" || r.RemainingSec != 20 || r.PreviousSHA256 != h.UpgradePreflight.PreviousSha256 {
		t.Fatal(r)
	}
	h.UpgradePreflight.PreviousSha256 += "a"
	if r := HeartbeatFromProto(h).Preflight; r.PreviousSHA256 != "" {
		t.Fatal(r)
	}
}

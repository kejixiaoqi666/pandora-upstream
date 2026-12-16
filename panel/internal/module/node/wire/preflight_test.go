package wire

import (
	"strings"
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

func TestAutoUpgradeReadinessOnWire(t *testing.T) {
	for _, ready := range []*bool{nil, new(false), new(true)} {
		h := &nodev1.Heartbeat{UpgradePreflight: &nodev1.UpgradePreflight{Process: "clear", Backup: "missing", AutoUpgradeReady: ready}}
		data, err := proto.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		var received nodev1.Heartbeat
		if err := proto.Unmarshal(data, &received); err != nil {
			t.Fatal(err)
		}
		if HeartbeatFromProto(&received).Preflight.AutoDeferred != (ready != nil && !*ready) {
			t.Fatal(h)
		}
	}
}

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

package render

import (
	"testing"
	"time"
)

func TestConfigDigestSensitivityAndStability(t *testing.T) {
	base := Request{
		Format:    FormatClash,
		ProxyUUID: "0b5d5d4e-7a1e-4c49-9d0e-3c3f0a6c2b11",
		UA:        "mihomo/1.19.0",
		Nodes:     benchNodesForDigest(t),
		InfoLines: []string{"剩余流量：9.00 GB", "套餐到期：2026-12-31"},
		Status:    Status{Upload: 10, Download: 20, Total: 1000, Expire: time.Unix(1800000000, 0)},
	}
	d1 := ConfigDigest(base, "wm1")

	// InfoLines and traffic Status do NOT affect Clash ConfigDigest
	changedTraffic := base
	changedTraffic.InfoLines = []string{"剩余流量：5.00 GB"}
	changedTraffic.Status.Download = 500
	if d2 := ConfigDigest(changedTraffic, "wm1"); d2 != d1 {
		t.Fatalf("traffic/InfoLines changed Clash ConfigDigest")
	}

	// Config mutations MUST change digest
	withPrefix := base
	withPrefix.ProtocolPrefix = true
	if ConfigDigest(withPrefix, "wm1") == d1 {
		t.Fatalf("ProtocolPrefix did not change ConfigDigest")
	}
	if ConfigDigest(base, "wm2") == d1 {
		t.Fatalf("wmMark did not change ConfigDigest")
	}
	mutatedNode := base
	mutatedNode.Nodes = append([]Node(nil), base.Nodes...)
	mutatedNode.Nodes[0].Port++
	if ConfigDigest(mutatedNode, "wm1") == d1 {
		t.Fatalf("node port did not change ConfigDigest")
	}

	// Singbox UA dialector sensitivity
	sb := base
	sb.Format = FormatSingbox
	sb.UA = "SFA/1.10.0"
	sbOld := ConfigDigest(sb, "")
	sb.UA = "SFA/1.12.0"
	if ConfigDigest(sb, "") == sbOld {
		t.Fatalf("Singbox UA did not change ConfigDigest")
	}

	// Shadowrocket Status sensitivity (STATUS line is embedded in body)
	sr := base
	sr.Format = FormatShadowrocket
	sr1 := ConfigDigest(sr, "")
	sr.Status.Download += 1024
	if ConfigDigest(sr, "") == sr1 {
		t.Fatalf("Shadowrocket Status did not change ConfigDigest")
	}
}

func benchNodesForDigest(t *testing.T) []Node {
	t.Helper()
	return []Node{
		{
			Name:   "HK-1",
			Type:   "vless",
			Host:   "hk.example.test",
			Port:   443,
			Config: map[string]any{"tls": true, "network": "ws", "ws-opts": map[string]any{"path": "/ws"}},
		},
	}
}

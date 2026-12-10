package service

import (
	"testing"
	"time"
)

func TestCanaryAssignmentIsUniquePerAccountAndEpoch(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	ips := []string{"198.51.100.10", "198.51.100.11"}
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	cfg := DefaultCanaryConfig()

	if _, err := AssignCanary(secret, 1, "sub-a", "user-a", "", "bait.example.test", "sni.example.test", ips, 1, now, cfg); err == nil {
		t.Fatal("未经过人工审核人点击确认不得自动签发观察组诱饵")
	}
	a, err := AssignCanary(secret, 1, "sub-a", "user-a", "admin-reviewer", "bait.example.test", "sni.example.test", ips, 1, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, err := AssignCanary(secret, 1, "sub-b", "user-b", "admin-reviewer", "bait.example.test", "sni.example.test", ips, 1, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	aEpoch2, err := AssignCanary(secret, 1, "sub-a", "user-a", "admin-reviewer", "bait.example.test", "sni.example.test", ips, 2, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a.BaitHost == b.BaitHost || a.BaitSNI == b.BaitSNI {
		t.Fatalf("不同账号必须拿到全局唯一 Host/SNI：%s vs %s", a.BaitHost, b.BaitHost)
	}
	if a.BaitHost == aEpoch2.BaitHost || a.BaitSNI == aEpoch2.BaitSNI {
		t.Fatalf("轮换 epoch 后必须签发全新诱饵：%s vs %s", a.BaitHost, aEpoch2.BaitHost)
	}
	if a.BaitPort < cfg.PortMin || a.BaitPort > cfg.PortMax {
		t.Fatalf("诱饵端口越界：%d", a.BaitPort)
	}
}

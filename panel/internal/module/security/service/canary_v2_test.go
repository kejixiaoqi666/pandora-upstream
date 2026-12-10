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

func TestCanaryClearanceAfterWindowWithRealUsage(t *testing.T) {
	secret := []byte("secret-canary-key-material-32bytes")
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cfg := DefaultCanaryConfig()
	b, err := AssignCanary(secret, 7, "sub-clean", "user-clean", "admin-reviewer", "bait.example.test", "sni.example.test", []string{"203.0.113.50"}, 1, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	b = RecordCanaryDelivery(b, now.Add(time.Hour))

	// 满 14 天但只活跃了 1 天（僵尸挂机），暂不直接当“已验证清白”放行
	b, vEarly := AdvanceCanaryLifecycle(b, 1, now.Add(15*24*time.Hour), cfg)
	if vEarly.Transitioned || b.Status != CanaryStatusObserving {
		t.Fatalf("无真实活跃天数的僵尸号不应提前清白退组：%+v", vEarly)
	}

	// 真实活跃 ≥ 5 天且满 14 天零触发 → 自动清白退组
	b, vClear := AdvanceCanaryLifecycle(b, 7, now.Add(15*24*time.Hour), cfg)
	if !vClear.Transitioned || b.Status != CanaryStatusCleared || !b.Retired {
		t.Fatalf("持续真实使用且满观察期零触发应自动清白退组：%+v binding=%+v", vClear, b)
	}
}

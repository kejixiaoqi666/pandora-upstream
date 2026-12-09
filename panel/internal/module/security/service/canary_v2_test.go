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

func TestCanaryAttributionProtectsSelfCheckAndPreDeliveryAndConfirmsLeaker(t *testing.T) {
	secret := []byte("secret-canary-key-material-32bytes")
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cfg := DefaultCanaryConfig()
	b, err := AssignCanary(secret, 7, "sub-leak", "user-leak", "admin-reviewer", "bait.example.test", "sni.example.test", []string{"203.0.113.50"}, 1, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	knownSelf := map[string]struct{}{"198.51.100.77": {}}

	// 1. 尚未拉取领走前：外界哪怕扫到这个端口也不能归因给尚未看过配置的人
	_, preV := EvaluateCanaryEvent(b, CanaryTriggerEvent{
		OccurredAt: now.Add(time.Hour), Kind: CanaryTriggerExternalProbe,
		SourceIP: "192.0.2.88", TargetIP: b.BaitIP, TargetPort: b.BaitPort,
	}, knownSelf, cfg)
	if !preV.Ignored || preV.Attributed {
		t.Fatalf("未领走前触发必须忽略：%+v", preV)
	}

	// 2. 用户拉取并领走诱饵；随后自己家宽发来的测活/认证请求绝不能误算内鬼
	b = RecordCanaryDelivery(b, now.Add(2*time.Hour))
	var selfV CanaryVerdict
	b, selfV = EvaluateCanaryEvent(b, CanaryTriggerEvent{
		OccurredAt: now.Add(3 * time.Hour), Kind: CanaryTriggerExternalProbe,
		SourceIP: "198.51.100.77", TargetIP: b.BaitIP, TargetPort: b.BaitPort,
	}, knownSelf, cfg)
	if !selfV.Ignored || selfV.Attributed || b.SelfCheckHits != 1 || b.HostileHits != 0 {
		t.Fatalf("用户自身客户端测活不可误判内鬼：%+v binding=%+v", selfV, b)
	}

	// 3. 外部陌生探测携带唯一 SNI 或击中专属端口 → 精准坐实 confirmed_insider
	var hitV CanaryVerdict
	b, hitV = EvaluateCanaryEvent(b, CanaryTriggerEvent{
		OccurredAt: now.Add(5 * time.Hour), Kind: CanaryTriggerExternalProbe,
		SourceIP: "192.0.2.99", TargetIP: b.BaitIP, TargetPort: b.BaitPort, TargetSNI: b.BaitSNI,
	}, knownSelf, cfg)
	if !hitV.Attributed || !hitV.Transitioned || b.Status != CanaryStatusConfirmedInsider {
		t.Fatalf("唯一 SNI/端口外部探测必须坐实 confirmed_insider：%+v binding=%+v", hitV, b)
	}

	// 4. 误伤一键回滚：作废旧诱饵，之后即使还有历史残余探测也不会再次触发
	b, rec := RollbackCanary(b, "admin-1", "经核实为第三方机场公共扫描回放误报", now.Add(6*time.Hour))
	if !b.Retired || b.Status != CanaryStatusRolledBack || rec.RetiredBaitSNI == "" {
		t.Fatalf("回滚状态与审计单不正确：binding=%+v rec=%+v", b, rec)
	}
	b, afterRollback := EvaluateCanaryEvent(b, CanaryTriggerEvent{
		OccurredAt: now.Add(7 * time.Hour), Kind: CanaryTriggerIntelMatch,
		TargetHost: b.BaitHost, TargetSNI: b.BaitSNI,
	}, knownSelf, cfg)
	if !afterRollback.Ignored || b.Status != CanaryStatusRolledBack {
		t.Fatalf("作废后的诱饵不可再重新归因：%+v", afterRollback)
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

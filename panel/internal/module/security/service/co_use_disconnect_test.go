package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// ① 同出口 IP NAT 多设备（含同公网 IPv4 多端口/多采样 + 同家庭宽带 IPv6 /64 多 SLAAC 地址）= 1，绝不误断。
func TestCoUseSameExitNATMultiDevicesCountAsOne(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	subID, userID := uuid.New(), uuid.New()
	snaps := []CoUseSubSnapshot{
		{
			SubscriptionID: subID,
			UserID:         userID,
			DeviceLimit:    2,
			Exits: []CoUseExitSample{
				{ExitIP: "203.0.113.10:51001"},
				{ExitIP: "203.0.113.10:51002"},
				{ExitIP: "203.0.113.10"},
				{ExitIP: "240e:3b0:1234:5678::a1"},
				{ExitIP: "240e:3b0:1234:5678:99ff:fe11:2233:4455"},
				{ExitIP: "[240e:3b0:1234:5678::b2]:62000"},
			},
		},
	}
	// 1 个 IPv4 公网出口 + 1 个 IPv6 /64 家庭前缀 = 2 <= DeviceLimit(2)，即使此前处于待观察也不会触发断连
	plan := DecideCoUseDisconnects(now, snaps, nil, map[uuid.UUID]time.Time{subID: now.Add(-time.Minute)}, true, 5*time.Minute)
	if len(plan.Disconnects) != 0 || len(plan.Restores) != 0 || len(plan.Pending) != 0 {
		t.Fatalf("同出口 NAT 多终端不应触发断连或滞留待观察：%+v", plan)
	}
}

// ② 跨不同出口 IP 超出 device_limit 时：首轮记入待观察、连续第 2 轮仍超限触发 5 分钟短时断连（保存原限速覆盖，管理员与不限设备数豁免，租约期内不重复建单）。
func TestCoUseCrossExitExceedsLimitDisconnects5Minutes(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	subExceed, userExceed := uuid.New(), uuid.New()
	subAdmin, userAdmin := uuid.New(), uuid.New()
	subUnlim, userUnlim := uuid.New(), uuid.New()
	prevSpeed := 50000

	snaps := []CoUseSubSnapshot{
		{
			SubscriptionID:   subExceed,
			UserID:           userExceed,
			DeviceLimit:      2,
			ThrottleOverride: &prevSpeed,
			Exits: []CoUseExitSample{
				{ExitIP: "198.51.100.11"},
				{ExitIP: "203.0.113.22"},
				{ExitIP: "192.0.2.33"},
			},
		},
		{
			SubscriptionID: subAdmin,
			UserID:         userAdmin,
			DeviceLimit:    1,
			IsAdmin:        true,
			Exits:          []CoUseExitSample{{ExitIP: "198.51.100.1"}, {ExitIP: "198.51.100.2"}},
		},
		{
			SubscriptionID: subUnlim,
			UserID:         userUnlim,
			DeviceLimit:    0, // 0 = 不限制设备数
			Exits:          []CoUseExitSample{{ExitIP: "198.51.100.3"}, {ExitIP: "198.51.100.4"}},
		},
	}

	// 第 1 次超限：先记入待观察，不立即断连
	plan1 := DecideCoUseDisconnects(now, snaps, nil, nil, true, 5*time.Minute)
	if len(plan1.Disconnects) != 0 {
		t.Fatalf("首次超限不应立即断连，得 %+v", plan1.Disconnects)
	}
	if len(plan1.Pending) != 1 || !plan1.Pending[subExceed].Equal(now) {
		t.Fatalf("仅普通超限订阅应进入待观察：%+v", plan1.Pending)
	}

	// 连续第 2 次 1 分钟采样仍超限：触发 5 分钟断连并清空该订阅待观察标记
	t2 := now.Add(time.Minute)
	plan := DecideCoUseDisconnects(t2, snaps, nil, plan1.Pending, true, 5*time.Minute)
	if len(plan.Disconnects) != 1 {
		t.Fatalf("连续 2 轮超限应对普通超限订阅产生 1 条断连，得 %+v", plan.Disconnects)
	}
	if len(plan.Pending) != 0 {
		t.Fatalf("已生成断连的订阅应移出待观察：%+v", plan.Pending)
	}
	d := plan.Disconnects[0]
	if d.SubscriptionID != subExceed || d.PeakDevices != 3 || d.DeviceLimit != 2 {
		t.Fatalf("断连详情不对：%+v", d)
	}
	if !d.BlockedUntil.Equal(t2.Add(5 * time.Minute)) {
		t.Fatalf("BlockedUntil = %v, want %v", d.BlockedUntil, t2.Add(5*time.Minute))
	}
	if d.PrevThrottleKbps == nil || *d.PrevThrottleKbps != 50000 {
		t.Fatalf("应保留原限速 50000 kbps，得 %v", d.PrevThrottleKbps)
	}

	// 租约生效期内（第 2 分钟）再次巡检：不重复新建租约，避免把临时 1kbps 覆盖污染进 prev_throttle_kbps
	throttledOne := 1
	snaps[0].ThrottleOverride = &throttledOne
	active := []model.CoUseDisconnectRow{
		{
			ID:               uuid.New(),
			SubscriptionID:   subExceed,
			UserID:           userExceed,
			PeakDevices:      3,
			DeviceLimit:      2,
			DisconnectedAt:   t2,
			BlockedUntil:     t2.Add(5 * time.Minute),
			ThrottleApplied:  true,
			PrevThrottleKbps: &prevSpeed,
		},
	}
	midPlan := DecideCoUseDisconnects(t2.Add(2*time.Minute), snaps, active, plan.Pending, true, 5*time.Minute)
	if len(midPlan.Disconnects) != 0 || len(midPlan.Restores) != 0 || len(midPlan.Pending) != 0 {
		t.Fatalf("5 分钟租约未到期时不应重复新建、提前恢复或滞留待观察：%+v", midPlan)
	}
}

// ③ 满 5 分钟到期后自动恢复原限速与连接。
func TestCoUseAutoRestoresAfter5Minutes(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	leaseID, subID, userID := uuid.New(), uuid.New(), uuid.New()
	prevSpeed := 100000
	active := []model.CoUseDisconnectRow{
		{
			ID:               leaseID,
			SubscriptionID:   subID,
			UserID:           userID,
			PeakDevices:      4,
			DeviceLimit:      2,
			DisconnectedAt:   t0,
			BlockedUntil:     t0.Add(5 * time.Minute),
			ThrottleApplied:  true,
			PrevThrottleKbps: &prevSpeed,
		},
	}
	// 即使在恢复这一刻滑动在线窗口里仍残留旧超限采样，当轮也必须先执行到期放行，不无缝续锁
	staleSnaps := []CoUseSubSnapshot{
		{
			SubscriptionID: subID,
			UserID:         userID,
			DeviceLimit:    2,
			CleanExitCount: 4,
		},
	}
	plan := DecideCoUseDisconnects(t0.Add(5*time.Minute), staleSnaps, active, nil, true, 5*time.Minute)
	if len(plan.Restores) != 1 || len(plan.Disconnects) != 0 || len(plan.Pending) != 0 {
		t.Fatalf("满 5 分钟应自动恢复且不在同轮重锁或记待观察：%+v", plan)
	}
	r := plan.Restores[0]
	if r.LeaseID != leaseID || r.Reason != coUseReasonExpired || r.PrevThrottleKbps == nil || *r.PrevThrottleKbps != 100000 {
		t.Fatalf("到期恢复动作不对：%+v", r)
	}
}

// ④ 自家服务器/自建中转出口（Own）与共用中转出口（Relay）一律剔除，不计入并发设备数。
func TestCoUseExcludesOwnAndSharedRelayExits(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	subID, userID := uuid.New(), uuid.New()
	snaps := []CoUseSubSnapshot{
		{
			SubscriptionID: subID,
			UserID:         userID,
			DeviceLimit:    2,
			Exits: []CoUseExitSample{
				{ExitIP: "198.51.100.10"},               // 家庭宽带 1
				{ExitIP: "203.0.113.20"},                // 手机蜂窝 2
				{ExitIP: "192.0.2.88", Own: true},       // 自家入口中转机
				{ExitIP: "192.0.2.89", Own: true},       // 标为「自己的机器」
				{ExitIP: "198.18.0.55", Relay: true},    // 20+ 订阅共用的机场中转/公共出口
				{ExitIP: "2001:db8:abcd::1", Own: true}, // 自有 IPv6 出口
			},
		},
	}
	if got := CleanCoUseExitCount(snaps[0]); got != 2 {
		t.Fatalf("剔除 Own 与 Relay 后干净出口数应为 2，得 %d", got)
	}
	plan := DecideCoUseDisconnects(now, snaps, nil, map[uuid.UUID]time.Time{subID: now.Add(-time.Minute)}, true, 5*time.Minute)
	if len(plan.Disconnects) != 0 || len(plan.Pending) != 0 {
		t.Fatalf("剔除自家与共用中转出口后未超限，不应断连或保留待观察：%+v", plan)
	}
}

// ⑤ 开关默认关闭时不产生任何断连；开关从开启改为关闭时立即回滚放行全部未恢复活跃租约。
func TestCoUseDefaultOffAndImmediateRollbackWhenDisabled(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sub1, u1 := uuid.New(), uuid.New()
	sub2, u2 := uuid.New(), uuid.New()

	snaps := []CoUseSubSnapshot{
		{SubscriptionID: sub1, UserID: u1, DeviceLimit: 1, CleanExitCount: 5},
		{SubscriptionID: sub2, UserID: u2, DeviceLimit: 2, CleanExitCount: 6},
	}

	// 默认关闭（enabled=false）且无历史租约：零动作并清空待观察
	offPlan := DecideCoUseDisconnects(now, snaps, nil, map[uuid.UUID]time.Time{sub1: now.Add(-time.Minute)}, false, 5*time.Minute)
	if len(offPlan.Disconnects) != 0 || len(offPlan.Restores) != 0 || len(offPlan.Pending) != 0 {
		t.Fatalf("开关关闭时不应产生任何断连或待观察：%+v", offPlan)
	}

	// 已有两条未到期活跃租约 + 一条已恢复历史租约，此时后台关掉开关：立即回滚两条未恢复租约
	doneAt := now.Add(-10 * time.Minute)
	active := []model.CoUseDisconnectRow{
		{
			ID:              uuid.New(),
			SubscriptionID:  sub1,
			UserID:          u1,
			PeakDevices:     5,
			DeviceLimit:     1,
			DisconnectedAt:  now.Add(-1 * time.Minute),
			BlockedUntil:    now.Add(4 * time.Minute), // 尚未到期
			ThrottleApplied: true,
		},
		{
			ID:              uuid.New(),
			SubscriptionID:  sub2,
			UserID:          u2,
			PeakDevices:     6,
			DeviceLimit:     2,
			DisconnectedAt:  now.Add(-2 * time.Minute),
			BlockedUntil:    now.Add(3 * time.Minute), // 尚未到期
			ThrottleApplied: false,
		},
		{
			ID:             uuid.New(),
			SubscriptionID: uuid.New(),
			UserID:         uuid.New(),
			PeakDevices:    3,
			DeviceLimit:    1,
			DisconnectedAt: now.Add(-20 * time.Minute),
			BlockedUntil:   now.Add(-15 * time.Minute),
			RestoredAt:     &doneAt, // 已恢复，不重复回滚
		},
	}

	rollbackPlan := DecideCoUseDisconnects(now, snaps, active, map[uuid.UUID]time.Time{sub1: now.Add(-time.Minute)}, false, 5*time.Minute)
	if len(rollbackPlan.Disconnects) != 0 || len(rollbackPlan.Pending) != 0 {
		t.Fatalf("关闭开关时不得新增断连且应清空待观察：%+v", rollbackPlan)
	}
	if len(rollbackPlan.Restores) != 2 {
		t.Fatalf("关闭开关应立即恢复 2 条未恢复活跃租约，得 %d 条：%+v", len(rollbackPlan.Restores), rollbackPlan.Restores)
	}
	for _, r := range rollbackPlan.Restores {
		if r.Reason != coUseReasonDisabled {
			t.Fatalf("关闭开关恢复原因应为 %q，得 %q", coUseReasonDisabled, r.Reason)
		}
	}
}

// ⑥ 防抖边界：单次切换网络超限第 2 轮恢复则清零；过久的旧采样不与后续尖峰配对；连续第 2 轮仍超限才断连。
func TestCoUseDebounceResetsOnSingleSpikeAndStaleStrike(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	subID, userID := uuid.New(), uuid.New()
	exceedSnap := []CoUseSubSnapshot{{SubscriptionID: subID, UserID: userID, DeviceLimit: 2, CleanExitCount: 3}}
	okSnap := []CoUseSubSnapshot{{SubscriptionID: subID, UserID: userID, DeviceLimit: 2, CleanExitCount: 2}}

	// 第 1 轮超限：仅进待观察
	p1 := DecideCoUseDisconnects(t0, exceedSnap, nil, nil, true, 5*time.Minute)
	if len(p1.Disconnects) != 0 || len(p1.Pending) != 1 {
		t.Fatalf("单次超限应仅记待观察：%+v", p1)
	}
	// 第 2 轮已降回上限内（切 WiFi/蜂窝单次尖峰）：清空待观察，不断连
	p2 := DecideCoUseDisconnects(t0.Add(time.Minute), okSnap, nil, p1.Pending, true, 5*time.Minute)
	if len(p2.Disconnects) != 0 || len(p2.Pending) != 0 {
		t.Fatalf("恢复正常后应清空待观察：%+v", p2)
	}
	// 再次出现第 1 轮超限
	tStart := t0.Add(2 * time.Minute)
	p3 := DecideCoUseDisconnects(tStart, exceedSnap, nil, p2.Pending, true, 5*time.Minute)
	if len(p3.Disconnects) != 0 || !p3.Pending[subID].Equal(tStart) {
		t.Fatalf("清零后的再次超限应重新从第 1 次计起：%+v", p3)
	}
	// 中间中断超过 coUsePendingMaxAge（如 6 分钟后才再次超限）：旧待观察失效，不立即断连
	tStale := tStart.Add(coUsePendingMaxAge + time.Minute)
	p4 := DecideCoUseDisconnects(tStale, exceedSnap, nil, p3.Pending, true, 5*time.Minute)
	if len(p4.Disconnects) != 0 || !p4.Pending[subID].Equal(tStale) {
		t.Fatalf("过期待观察不应直接触发断连：%+v", p4)
	}
	// 1 分钟后连续第 2 次仍超限：触发断连
	p5 := DecideCoUseDisconnects(tStale.Add(time.Minute), exceedSnap, nil, p4.Pending, true, 5*time.Minute)
	if len(p5.Disconnects) != 1 || len(p5.Pending) != 0 {
		t.Fatalf("连续 2 次有效超限应触发断连：%+v", p5)
	}
}

// ⑦ 恢复限速前核对不按状态过滤的当前 Override：仅当前值仍为 1 kbps 时还原；人工改过标注人工修改；订阅已不存在标注不存在。
func TestResolveCoUseRestoreChecksManualOverride(t *testing.T) {
	act := CoUseRestoreAction{
		LeaseID:         uuid.New(),
		SubscriptionID:  uuid.New(),
		Reason:          coUseReasonExpired,
		ThrottleApplied: true,
	}
	one := 1
	manual2k := 2000
	zeroUnlim := 0

	if restore, reason := resolveCoUseRestore(act, &CoUseThrottleState{ThrottleOverride: &one}); !restore || reason != coUseReasonExpired {
		t.Fatalf("当前仍为 1kbps 应还原并保留原原因：restore=%v reason=%q", restore, reason)
	}
	if restore, reason := resolveCoUseRestore(act, &CoUseThrottleState{ThrottleOverride: &manual2k}); restore || reason != coUseReasonManualOverride {
		t.Fatalf("管理员改为 2000kbps 时不应覆盖并应标注人工修改：restore=%v reason=%q", restore, reason)
	}
	if restore, reason := resolveCoUseRestore(act, &CoUseThrottleState{ThrottleOverride: &zeroUnlim}); restore || reason != coUseReasonManualOverride {
		t.Fatalf("管理员改为 0 不限速时不应覆盖并应标注人工修改：restore=%v reason=%q", restore, reason)
	}
	if restore, reason := resolveCoUseRestore(act, &CoUseThrottleState{ThrottleOverride: nil}); restore || reason != coUseReasonManualOverride {
		t.Fatalf("管理员取消覆盖（跟随套餐 nil）时不应覆盖并应标注人工修改：restore=%v reason=%q", restore, reason)
	}
	if restore, reason := resolveCoUseRestore(act, nil); restore || reason != coUseReasonSubMissing {
		t.Fatalf("订阅已不存在找不到时不应调 RestoreThrottle 并应标注不存在：restore=%v reason=%q", restore, reason)
	}
	strictAct := CoUseRestoreAction{Reason: coUseReasonExpired, ThrottleApplied: false}
	if restore, reason := resolveCoUseRestore(strictAct, &CoUseThrottleState{ThrottleOverride: &manual2k}); restore || reason != coUseReasonExpired {
		t.Fatalf("strict 未下发限速不应标人工修改：restore=%v reason=%q", restore, reason)
	}
}

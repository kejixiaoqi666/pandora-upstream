package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
)

type fakeCanarySubs struct {
	subByUser map[uuid.UUID]uuid.UUID
	hostZone  string
	sniZone   string
	baitIPs   []string
}

func (f fakeCanarySubs) UserActiveSubscription(_ context.Context, userID uuid.UUID) (CanarySubInfo, bool, error) {
	id, ok := f.subByUser[userID]
	if !ok {
		return CanarySubInfo{}, false, nil
	}
	return CanarySubInfo{SubscriptionID: id, UserID: userID, Active: true}, true, nil
}

func (f fakeCanarySubs) CanaryBaitDefaults(_ context.Context) (string, string, []string) {
	return f.hostZone, f.sniZone, f.baitIPs
}

type fakeCoUseController struct {
	mu         sync.Mutex
	metas      map[uuid.UUID]CoUseSubMeta
	inactive   map[uuid.UUID]bool
	ended      map[uuid.UUID]bool
	counts     []CoUseExitCount
	kicked     map[uuid.UUID]int
	restored   map[uuid.UUID]*int
	rechecks   int
	kickErr    error
	restoreErr error
	onKick     func(subID uuid.UUID, kbps int)
}

func (f *fakeCoUseController) OnlineWindow(context.Context) time.Duration { return 5 * time.Minute }

func (f *fakeCoUseController) SubDeviceLimits(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]CoUseSubMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[uuid.UUID]CoUseSubMeta, len(ids))
	for _, id := range ids {
		if f.inactive[id] {
			continue
		}
		if m, ok := f.metas[id]; ok {
			out[id] = m
		}
	}
	return out, nil
}

func (f *fakeCoUseController) SubThrottleStates(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]CoUseThrottleState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[uuid.UUID]CoUseThrottleState, len(ids))
	for _, id := range ids {
		if m, ok := f.metas[id]; ok {
			out[id] = CoUseThrottleState{ThrottleOverride: m.ThrottleOverride}
		}
	}
	return out, nil
}

func (f *fakeCoUseController) CleanExitCounts(context.Context, time.Time) ([]CoUseExitCount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts, nil
}

func (f *fakeCoUseController) ApplyThrottleKick(_ context.Context, subID uuid.UUID, expect *int, kbps int) (bool, error) {
	if f.onKick != nil {
		f.onKick(subID, kbps)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kickErr != nil {
		return false, f.kickErr
	}
	m, ok := f.metas[subID]
	if ok && !eqIntPtr(m.ThrottleOverride, expect) {
		return false, nil
	}
	if f.kicked == nil {
		f.kicked = map[uuid.UUID]int{}
	}
	f.kicked[subID] = kbps
	if ok {
		k := kbps
		m.ThrottleOverride = &k
		f.metas[subID] = m
	}
	return true, nil
}

func (f *fakeCoUseController) RestoreThrottle(_ context.Context, subID uuid.UUID, prev *int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restoreErr != nil {
		return false, f.restoreErr
	}
	m, ok := f.metas[subID]
	if !ok {
		return false, ErrCoUseSubNotFound
	}
	if f.ended[subID] {
		return false, ErrCoUseSubEnded
	}
	if m.ThrottleOverride == nil || *m.ThrottleOverride != CoUseThrottleKickKbps {
		return false, nil
	}
	if f.restored == nil {
		f.restored = map[uuid.UUID]*int{}
	}
	f.restored[subID] = cloneIntPtr(prev)
	m.ThrottleOverride = cloneIntPtr(prev)
	f.metas[subID] = m
	return true, nil
}

func eqIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (f *fakeCoUseController) TriggerStrictRecheck(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rechecks++
	return nil
}

func TestGuardV2ReviewQueueCanaryAndArchiveOnlyPG(t *testing.T) {
	e := newPGEnv(t)
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x09}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UseCanarySecret(keys.Derive("pandora/hmac/guard-canary/v1", 32))

	suspect := e.user("suspect-v2@example.test")
	heavyUser := e.user("heavy-clean@example.test")
	subSuspect := uuid.New()
	e.svc.UseCanarySubLookup(fakeCanarySubs{
		subByUser: map[uuid.UUID]uuid.UUID{suspect: subSuspect},
		hostZone:  "canary.example.test",
		sniZone:   "sni.example.test",
		baitIPs:   []string{"198.51.100.250"},
	})

	// 加一条黑名单 IP 规则：高流量真实用户偶发命中一次，只留档不告警不进审核队列
	if _, err := e.svc.AddRules(e.ctx, AddRulesInput{
		Kind:   KindIP,
		Action: ActionDeny,
		Scope:  ScopeSubscription,
		Values: []string{"203.0.113.199"},
		Note:   "公开风险源",
	}); err != nil {
		t.Fatal(err)
	}

	now := e.svc.clock()
	rows := leakyRows(suspect, now)
	// 高流量用户：连续 6 天正常家宽 Clash 拉取 + 20 GiB 真实流量 + 1 次偶发黑名单拉取
	for d := 0; d < 6; d++ {
		rows = append(rows, FetchRow{
			At:        now.Add(-time.Duration(d*24+2) * time.Hour),
			IP:        fmt.Sprintf("198.51.100.%d", 80+d),
			UserAgent: "clash-verge/1.7",
			Family:    "clash",
			Result:    "ok",
			UserID:    &heavyUser,
		})
	}
	rows = append(rows, FetchRow{
		At:        now.Add(-1 * time.Hour),
		IP:        "203.0.113.199",
		UserAgent: "clash-verge/1.7",
		Family:    "clash",
		Result:    "ok",
		UserID:    &heavyUser,
	})
	e.src.rows = rows
	e.src.facts = []AccountFact{
		{UserID: suspect, Created: now.Add(-10 * 24 * time.Hour), Active: true, UsedBytes: 0},
		{UserID: heavyUser, Created: now.Add(-60 * 24 * time.Hour), Active: true, UsedBytes: 20 << 30},
	}

	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}

	// 1. 人工审核队列只含低流量脚本异常的 suspect，不含高流量偶发黑名单的 heavyUser
	queue, qTotal, err := e.svc.ListReviewQueue(e.ctx, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if qTotal != 1 || len(queue) != 1 || queue[0].UserID != suspect {
		t.Fatalf("审核队列应仅有 suspect 1 人，得 total=%d items=%+v", qTotal, queue)
	}
	if queue[0].LeakScore < 75 || len(queue[0].V2Evidence) == 0 {
		t.Fatalf("suspect 应具备高外泄分与完整证据链：%+v", queue[0])
	}

	// 2. 高流量偶发黑名单用户在全量判定表中带 ArchiveOnlyNote，但不在待处理（pending=true）告警列表中
	pending, _, err := e.svc.ListVerdicts(e.ctx, "", true, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, pv := range pending {
		if pv.UserID == heavyUser {
			t.Fatalf("高流量偶发黑名单仅留档账号不应出现在待处理告警中：%+v", pv)
		}
	}
	allVerdicts, _, err := e.svc.ListVerdicts(e.ctx, "", false, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	var heavyVerdict *VerdictView
	for i := range allVerdicts {
		if allVerdicts[i].UserID == heavyUser {
			heavyVerdict = &allVerdicts[i]
		}
	}
	if heavyVerdict == nil || heavyVerdict.ArchiveOnlyNote == "" || heavyVerdict.ManualReviewRequired {
		t.Fatalf("heavyUser 应保留仅留档备注且无需人工审核：%+v", heavyVerdict)
	}

	// 3. 人工点击批准入观察组并签发唯一诱饵
	cb, err := e.svc.ApproveWatchGroup(e.ctx, suspect, ApproveWatchInput{Reason: "低流高频脚本拉取，入观察组验证"})
	if err != nil {
		t.Fatal(err)
	}
	if cb.Status != CanaryStatusObserving || cb.Epoch != 0 || cb.BaitHost == "" || cb.BaitSNI == "" || cb.WatchGroupID <= 0 {
		t.Fatalf("唯一诱饵签发异常：%+v", cb)
	}
	// 批准后移出待审核清单，且下一轮 RunBehavior 不会重新弹回审核清单
	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}
	_, qTotalAfter, err := e.svc.ListReviewQueue(e.ctx, 50, 0)
	if err != nil || qTotalAfter != 0 {
		t.Fatalf("已批准观察中的账号不应重复回弹进审核清单：total=%d err=%v", qTotalAfter, err)
	}

	// 4. 误伤一键回滚：废弃槽位并移出观察组；再次批准使用新 epoch=1
	rolled, err := e.svc.RollbackCanaryBinding(e.ctx, cb.BindingID, "用户反馈自建脚本更新配置，确认误伤")
	if err != nil {
		t.Fatal(err)
	}
	if rolled.Status != CanaryStatusRolledBack || !rolled.Retired {
		t.Fatalf("回滚状态不对：%+v", rolled)
	}
	cbNext, err := e.svc.ApproveWatchGroup(e.ctx, suspect, ApproveWatchInput{Reason: "二次核验"})
	if err != nil {
		t.Fatal(err)
	}
	if cbNext.Epoch != 1 || cbNext.BindingID == cb.BindingID {
		t.Fatalf("重新签发应递增 epoch=1 并换新 binding_id：old=%s new=%+v", cb.BindingID, cbNext)
	}
}

func TestCoUseEnforceAndSettingsDisableRollbackPG(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("couse-family@example.test")
	subID := uuid.New()
	prevKbps := 80000
	ctrl := &fakeCoUseController{
		metas: map[uuid.UUID]CoUseSubMeta{
			subID: {
				SubscriptionID:   subID,
				UserID:           u,
				DeviceLimit:      2,
				ThrottleOverride: &prevKbps,
				PolicyStrict:     false,
			},
		},
		counts: []CoUseExitCount{{SubscriptionID: subID, CleanExits: 4}},
	}
	e.svc.UseCoUseController(ctrl)

	// 默认开关关闭：执行巡检不产生任何断连租约
	st, err := e.svc.GetSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.CouseDisconnect || st.CouseDisconnectMinutes != 5 {
		t.Fatalf("couse_disconnect 默认应为 false/5m，得 %+v", st)
	}
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 0 {
		t.Fatalf("默认关闭不应断连：res=%+v err=%v", res, err)
	}

	// 开启开关（5 分钟）：第 1 轮超限仅进待观察、不断连；连续第 2 轮（1 分钟后）仍超限才下发 1kbps 并持久化租约
	curNow := e.svc.clock()
	e.svc.now = func() time.Time { return curNow }
	st.CouseDisconnect = true
	st.CouseDisconnectMinutes = 5
	if _, err := e.svc.SaveSettings(e.ctx, st, "开启合用短时断连"); err != nil {
		t.Fatal(err)
	}
	res1, err := e.svc.EnforceCoUseDisconnects(e.ctx)
	if err != nil || res1.Disconnected != 0 || len(ctrl.kicked) != 0 {
		t.Fatalf("单次超限应仅进入待观察、不应断连：res=%+v kicked=%v err=%v", res1, ctrl.kicked, err)
	}
	curNow = curNow.Add(time.Minute)
	res, err := e.svc.EnforceCoUseDisconnects(e.ctx)
	if err != nil || res.Disconnected != 1 {
		t.Fatalf("连续 2 轮超限后应断连 1 份超限订阅：res=%+v err=%v", res, err)
	}
	if ctrl.kicked[subID] != 1 {
		t.Fatalf("loose 策略应设 1kbps 限速，得 %v", ctrl.kicked)
	}
	floors, err := e.svc.ActiveDisconnectFloors(e.ctx, e.svc.clock())
	if err != nil || floors[subID] <= 2 {
		t.Fatalf("生效期内应返回断连水位：floors=%v err=%v", floors, err)
	}
	rows, total, err := e.svc.ListCoUseDisconnects(e.ctx, true, 20, 0)
	if err != nil || total != 1 || len(rows) != 1 || rows[0].Email != "couse-family@example.test" {
		t.Fatalf("活跃断连列表不对：total=%d rows=%+v err=%v", total, rows, err)
	}

	// 后台关闭开关：SaveSettings 提交后立即回滚恢复现存活跃租约并还原原限速 80000 kbps
	st.CouseDisconnect = false
	if _, err := e.svc.SaveSettings(e.ctx, st, "关闭合用短时断连"); err != nil {
		t.Fatal(err)
	}
	activeAfter, activeTotal, err := e.svc.ListCoUseDisconnects(e.ctx, true, 20, 0)
	if err != nil || activeTotal != 0 || len(activeAfter) != 0 {
		t.Fatalf("关闭开关后活跃租约应立即清零：total=%d rows=%+v err=%v", activeTotal, activeAfter, err)
	}
	if ptr, ok := ctrl.restored[subID]; !ok || ptr == nil || *ptr != 80000 {
		t.Fatalf("关闭开关应立即恢复原限速 80000 kbps：%+v", ctrl.restored)
	}
}

func TestCoUseLeaseBeforeThrottleAndRestartRecoveryPG(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("couse-restart@example.test")
	subID := uuid.New()
	prevKbps := 80000
	curNow := e.svc.clock()
	e.svc.now = func() time.Time { return curNow }

	var kickSawLease bool
	ctrl := &fakeCoUseController{
		metas: map[uuid.UUID]CoUseSubMeta{
			subID: {
				SubscriptionID:   subID,
				UserID:           u,
				DeviceLimit:      2,
				ThrottleOverride: &prevKbps,
			},
		},
		counts: []CoUseExitCount{{SubscriptionID: subID, CleanExits: 4}},
	}
	ctrl.onKick = func(gotSub uuid.UUID, kbps int) {
		if gotSub != subID || kbps != 1 {
			return
		}
		active, total, err := e.svc.ListCoUseDisconnects(e.ctx, true, 10, 0)
		if err == nil && total == 1 && len(active) == 1 && active[0].SubscriptionID == subID && active[0].ThrottleApplied {
			kickSawLease = true
		}
	}
	e.svc.UseCoUseController(ctrl)

	st, err := e.svc.GetSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.CouseDisconnect = true
	st.CouseDisconnectMinutes = 5
	if _, err := e.svc.SaveSettings(e.ctx, st, "测试先写租约再限速与重启恢复"); err != nil {
		t.Fatal(err)
	}

	// 1. 下发限速失败时，刚插入的租约必须立即回滚为已恢复，避免残留悬空租约
	ctrl.kickErr = errors.New("mock throttle write timeout")
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 0 {
		t.Fatalf("第 1 轮仅待观察不应失败或断连：res=%+v err=%v", res, err)
	}
	curNow = curNow.Add(time.Minute)
	resFail, err := e.svc.EnforceCoUseDisconnects(e.ctx)
	if err == nil || resFail.Disconnected != 0 {
		t.Fatalf("ApplyThrottleKick 失败应返回错误且不计 Disconnected：res=%+v err=%v", resFail, err)
	}
	if !kickSawLease {
		t.Fatal("必须在 ApplyThrottleKick 调用前先把租约写入 PostgreSQL")
	}
	activeOnFail, totalActiveFail, err := e.svc.ListCoUseDisconnects(e.ctx, true, 10, 0)
	if err != nil || totalActiveFail != 0 || len(activeOnFail) != 0 {
		t.Fatalf("限速失败回滚后不应残留活跃租约：total=%d rows=%+v err=%v", totalActiveFail, activeOnFail, err)
	}
	histFail, _, err := e.svc.ListCoUseDisconnects(e.ctx, false, 10, 0)
	if err != nil || len(histFail) != 1 || histFail[0].RestoreReason != coUseReasonKickFailed {
		t.Fatalf("限速失败回滚租约原因不对：rows=%+v err=%v", histFail, err)
	}

	// 2. 重新通过两轮确认写明租约并下发 1 kbps 成功后，构造全新 Service 模拟进程重启，验证到期后能正常恢复原限速
	ctrl.kickErr = nil
	kickSawLease = false
	curNow = curNow.Add(time.Minute)
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 0 {
		t.Fatalf("重新进入第 1 轮待观察失败：res=%+v err=%v", res, err)
	}
	curNow = curNow.Add(time.Minute)
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 1 {
		t.Fatalf("连续第 2 轮应成功写入租约并下发 1kbps：res=%+v err=%v", res, err)
	}
	if !kickSawLease || ctrl.kicked[subID] != 1 {
		t.Fatalf("应先落库再下发 1kbps：sawLease=%v kicked=%v", kickSawLease, ctrl.kicked)
	}

	// 模拟面板/worker 重启：全新 Service 仅共享 DB 与控制器，无任何内存态
	restartedSvc := New(e.svc.repo, e.svc.audit.(*auditsvc.Service), nil)
	restartedSvc.UseTx(e.svc.tx)
	restartedSvc.UseBehavior(e.src, e.svc.dir, e.act)
	restartedSvc.UseCoUseController(ctrl)
	restartedSvc.now = func() time.Time { return curNow }

	// 未满 5 分钟前重启后巡检：保持租约与 1 kbps
	curNow = curNow.Add(3 * time.Minute)
	if resMid, err := restartedSvc.EnforceCoUseDisconnects(e.ctx); err != nil || resMid.Restored != 0 {
		t.Fatalf("重启后未到期不应提前恢复：res=%+v err=%v", resMid, err)
	}
	// 满 5 分钟后：重启后的 Service 通过 Postgres 租约自动还原 80000 kbps 并释放租约
	curNow = curNow.Add(2 * time.Minute)
	resRestore, err := restartedSvc.EnforceCoUseDisconnects(e.ctx)
	if err != nil || resRestore.Restored != 1 {
		t.Fatalf("重启后到期应自动恢复 1 条租约：res=%+v err=%v", resRestore, err)
	}
	if ptr, ok := ctrl.restored[subID]; !ok || ptr == nil || *ptr != 80000 {
		t.Fatalf("重启恢复后应还原回原限速 80000 kbps：%+v", ctrl.restored)
	}
	if ptr := ctrl.metas[subID].ThrottleOverride; ptr == nil || *ptr != 80000 {
		t.Fatalf("控制器当前限速应恢复为 80000 kbps，得 %v", ptr)
	}
}

func TestCoUseRestoreSkipsWhenAdminManuallyChangedThrottlePG(t *testing.T) {
	e := newPGEnv(t)
	u1 := e.user("couse-manual-edit@example.test")
	u2 := e.user("couse-manual-clear@example.test")
	sub1, sub2 := uuid.New(), uuid.New()
	prev1, prev2 := 80000, 50000
	curNow := e.svc.clock()
	e.svc.now = func() time.Time { return curNow }

	ctrl := &fakeCoUseController{
		metas: map[uuid.UUID]CoUseSubMeta{
			sub1: {SubscriptionID: sub1, UserID: u1, DeviceLimit: 2, ThrottleOverride: &prev1},
			sub2: {SubscriptionID: sub2, UserID: u2, DeviceLimit: 2, ThrottleOverride: &prev2},
		},
		counts: []CoUseExitCount{{SubscriptionID: sub1, CleanExits: 4}},
	}
	e.svc.UseCoUseController(ctrl)

	st, err := e.svc.GetSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.CouseDisconnect = true
	st.CouseDisconnectMinutes = 5
	if _, err := e.svc.SaveSettings(e.ctx, st, "开启合用短时断连"); err != nil {
		t.Fatal(err)
	}

	// A. 到期路径：sub1 连续两轮超限触发 1kbps，期间管理员改为 2000kbps，5m 后自动巡检释放但不得覆写 2000kbps
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 0 {
		t.Fatalf("sub1 第 1 轮应待观察：res=%+v err=%v", res, err)
	}
	curNow = curNow.Add(time.Minute)
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 1 {
		t.Fatalf("sub1 第 2 轮应断连 1 份订阅：res=%+v err=%v", res, err)
	}
	manual2k := 2000
	m1 := ctrl.metas[sub1]
	m1.ThrottleOverride = &manual2k
	ctrl.metas[sub1] = m1

	curNow = curNow.Add(5 * time.Minute)
	ctrl.counts = nil
	resExp, err := e.svc.EnforceCoUseDisconnects(e.ctx)
	if err != nil || resExp.Restored != 1 {
		t.Fatalf("sub1 到期释放失败：res=%+v err=%v", resExp, err)
	}

	// B. 关开关路径：sub2 连续两轮超限触发 1kbps，期间管理员清空覆盖（nil），关开关立即释放但不得覆写回 50000
	ctrl.counts = []CoUseExitCount{{SubscriptionID: sub2, CleanExits: 5}}
	curNow = curNow.Add(time.Minute)
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 0 {
		t.Fatalf("sub2 第 1 轮应待观察：res=%+v err=%v", res, err)
	}
	curNow = curNow.Add(time.Minute)
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 1 {
		t.Fatalf("sub2 第 2 轮应断连 1 份订阅：res=%+v err=%v", res, err)
	}
	m2 := ctrl.metas[sub2]
	m2.ThrottleOverride = nil
	ctrl.metas[sub2] = m2

	ctrl.counts = nil
	st.CouseDisconnect = false
	if _, err := e.svc.SaveSettings(e.ctx, st, "关闭触发提前释放"); err != nil {
		t.Fatal(err)
	}

	if len(ctrl.restored) != 0 {
		t.Fatalf("管理员手动改过限速后绝不能调用 RestoreThrottle 覆盖：%+v", ctrl.restored)
	}
	if ctrl.metas[sub1].ThrottleOverride == nil || *ctrl.metas[sub1].ThrottleOverride != 2000 {
		t.Fatalf("sub1 人工新限速 2000 应完整保留，得 %v", ctrl.metas[sub1].ThrottleOverride)
	}
	if ctrl.metas[sub2].ThrottleOverride != nil {
		t.Fatalf("sub2 人工清空限速(nil)应完整保留，得 %v", ctrl.metas[sub2].ThrottleOverride)
	}

	hist, total, err := e.svc.ListCoUseDisconnects(e.ctx, false, 10, 0)
	if err != nil || total != 2 || len(hist) != 2 {
		t.Fatalf("租约记录数不对：total=%d rows=%+v err=%v", total, hist, err)
	}
	for _, h := range hist {
		if h.RestoreReason != coUseReasonManualOverride {
			t.Fatalf("sub %s restore_reason = %q, want %q", h.SubscriptionID, h.RestoreReason, coUseReasonManualOverride)
		}
	}
}

func TestCoUseRestoreNonActiveEndedAndTransientRetryPG(t *testing.T) {
	e := newPGEnv(t)
	u := e.user("couse-nonactive@example.test")
	subNonActive, subToggle, subRetry, subEnded, subDeleted := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	p80, p60, p40 := 80000, 60000, 40000
	curNow := e.svc.clock()
	e.svc.now = func() time.Time { return curNow }

	ctrl := &fakeCoUseController{
		metas: map[uuid.UUID]CoUseSubMeta{
			subNonActive: {SubscriptionID: subNonActive, UserID: u, DeviceLimit: 2, ThrottleOverride: &p80},
			subToggle:    {SubscriptionID: subToggle, UserID: u, DeviceLimit: 2, ThrottleOverride: &p60},
			subRetry:     {SubscriptionID: subRetry, UserID: u, DeviceLimit: 2, ThrottleOverride: &p40},
			subEnded:     {SubscriptionID: subEnded, UserID: u, DeviceLimit: 2, ThrottleOverride: &p80},
			subDeleted:   {SubscriptionID: subDeleted, UserID: u, DeviceLimit: 2, ThrottleOverride: &p80},
		},
		inactive: map[uuid.UUID]bool{},
		ended:    map[uuid.UUID]bool{},
		counts: []CoUseExitCount{
			{SubscriptionID: subNonActive, CleanExits: 4},
			{SubscriptionID: subToggle, CleanExits: 4},
			{SubscriptionID: subRetry, CleanExits: 4},
			{SubscriptionID: subEnded, CleanExits: 4},
			{SubscriptionID: subDeleted, CleanExits: 4},
		},
	}
	e.svc.UseCoUseController(ctrl)

	st, err := e.svc.GetSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.CouseDisconnect = true
	st.CouseDisconnectMinutes = 5
	if _, err := e.svc.SaveSettings(e.ctx, st, "测试非 active 恢复与错误重试"); err != nil {
		t.Fatal(err)
	}

	// 连续两轮触发 5 份订阅断连（均写 1 kbps）
	if _, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil {
		t.Fatal(err)
	}
	curNow = curNow.Add(time.Minute)
	if res, err := e.svc.EnforceCoUseDisconnects(e.ctx); err != nil || res.Disconnected != 5 {
		t.Fatalf("应触发 5 条断连租约：res=%+v err=%v", res, err)
	}

	// 1. 租约期间：subNonActive 与 subToggle 均变为非 active（SubDeviceLimits 会跳过它们）；
	// subToggle 在到期前恢复 active，subNonActive 到期时仍是非 active；
	// subEnded 进入终态停用；subDeleted 被删除；先注入临时错误测重试不丢租约。
	ctrl.inactive[subNonActive] = true
	ctrl.inactive[subToggle] = true
	ctrl.ended[subEnded] = true
	delete(ctrl.metas, subDeleted)
	ctrl.counts = nil

	// 到期前一刻 subToggle 先恢复 active
	ctrl.inactive[subToggle] = false
	curNow = curNow.Add(5 * time.Minute)

	// 若 RestoreThrottle 返回临时错误，所有要调 RestoreThrottle 的租约不得被提前标成已恢复，下轮须重试
	ctrl.restoreErr = errors.New("temporary pg deadlock")
	resTmp, errTmp := e.svc.EnforceCoUseDisconnects(e.ctx)
	if errTmp == nil {
		t.Fatal("RestoreThrottle 临时失败应返回错误")
	}
	// 仅 subDeleted（在 SubThrottleStates 查不到，无需 RestoreThrottle）在这一轮标成已恢复；其余 4 条须保持活跃等待重试
	if resTmp.Restored != 1 {
		t.Fatalf("仅不存在的 subDeleted 应先释出，其余须保留重试：res=%+v", resTmp)
	}
	stillActive, activeCnt, err := e.svc.ListCoUseDisconnects(e.ctx, true, 20, 0)
	if err != nil || activeCnt != 4 || len(stillActive) != 4 {
		t.Fatalf("临时错误期间其余 4 条租约绝不能丢失活跃状态：total=%d rows=%+v err=%v", activeCnt, stillActive, err)
	}

	// 清除临时错误后下轮巡检：subNonActive / subToggle / subRetry 均还原原限速，subEnded 标「订阅已停用，未还原」
	ctrl.restoreErr = nil
	resOk, errOk := e.svc.EnforceCoUseDisconnects(e.ctx)
	if errOk != nil || resOk.Restored != 4 {
		t.Fatalf("下轮重试应完成其余 4 条恢复：res=%+v err=%v", resOk, errOk)
	}
	// subNonActive 之后重新激活：原限速 80000 早已还原，不会卡在 1 kbps
	ctrl.inactive[subNonActive] = false
	if got := ctrl.metas[subNonActive].ThrottleOverride; got == nil || *got != 80000 {
		t.Fatalf("非 active 到期后仍应还原回 80000 kbps，得 %v", got)
	}
	if got := ctrl.metas[subToggle].ThrottleOverride; got == nil || *got != 60000 {
		t.Fatalf("租约期切回 active 到期应还原 60000 kbps，得 %v", got)
	}
	if got := ctrl.metas[subRetry].ThrottleOverride; got == nil || *got != 40000 {
		t.Fatalf("重试后 subRetry 应还原 40000 kbps，得 %v", got)
	}

	hist, _, err := e.svc.ListCoUseDisconnects(e.ctx, false, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	reasonBySub := make(map[uuid.UUID]string, len(hist))
	for _, h := range hist {
		reasonBySub[h.SubscriptionID] = h.RestoreReason
	}
	if reasonBySub[subEnded] != coUseReasonSubEnded {
		t.Fatalf("停用订阅恢复原因 = %q, want %q", reasonBySub[subEnded], coUseReasonSubEnded)
	}
	if reasonBySub[subDeleted] != coUseReasonSubMissing {
		t.Fatalf("删除订阅恢复原因 = %q, want %q", reasonBySub[subDeleted], coUseReasonSubMissing)
	}
	for _, id := range []uuid.UUID{subNonActive, subToggle, subRetry} {
		if reasonBySub[id] != coUseReasonExpired {
			t.Fatalf("sub %s 恢复原因 = %q, want %q", id, reasonBySub[id], coUseReasonExpired)
		}
	}
}

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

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
	metas    map[uuid.UUID]CoUseSubMeta
	counts   []CoUseExitCount
	kicked   map[uuid.UUID]int
	restored map[uuid.UUID]*int
	rechecks int
}

func (f *fakeCoUseController) OnlineWindow(context.Context) time.Duration { return 5 * time.Minute }

func (f *fakeCoUseController) SubDeviceLimits(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]CoUseSubMeta, error) {
	out := make(map[uuid.UUID]CoUseSubMeta, len(ids))
	for _, id := range ids {
		if m, ok := f.metas[id]; ok {
			out[id] = m
		}
	}
	return out, nil
}

func (f *fakeCoUseController) CleanExitCounts(context.Context, time.Time) ([]CoUseExitCount, error) {
	return f.counts, nil
}

func (f *fakeCoUseController) ApplyThrottleKick(_ context.Context, subID uuid.UUID, kbps int) error {
	if f.kicked == nil {
		f.kicked = map[uuid.UUID]int{}
	}
	f.kicked[subID] = kbps
	return nil
}

func (f *fakeCoUseController) RestoreThrottle(_ context.Context, subID uuid.UUID, prev *int) error {
	if f.restored == nil {
		f.restored = map[uuid.UUID]*int{}
	}
	f.restored[subID] = prev
	return nil
}

func (f *fakeCoUseController) TriggerStrictRecheck(context.Context) error {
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

	// 开启开关（5 分钟）：触发 1kbps 限速踢线并持久化租约
	st.CouseDisconnect = true
	st.CouseDisconnectMinutes = 5
	if _, err := e.svc.SaveSettings(e.ctx, st, "开启合用短时断连"); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.EnforceCoUseDisconnects(e.ctx)
	if err != nil || res.Disconnected != 1 {
		t.Fatalf("开启后应断连 1 份超限订阅：res=%+v err=%v", res, err)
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

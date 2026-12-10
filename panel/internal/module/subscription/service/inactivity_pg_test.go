package service

// 订阅不活跃暂停的 PG 集成测试：预告 → 暂停 → 拉取回提示 → 自助恢复；手动暂停的恢复权限；豁免；续费重新计时。

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

type fakeInactSettings struct{ p settingssvc.InactivityPause }

func (f *fakeInactSettings) InactivityPause(context.Context) (settingssvc.InactivityPause, error) {
	return f.p, nil
}

func (f *fakeInactSettings) SetInactivityPause(_ context.Context, p settingssvc.InactivityPause) (bool, error) {
	f.p = p
	return true, nil
}

type fakeInactUsage struct {
	bytes map[uuid.UUID]int64
	short bool // 流量数据没覆盖整个窗口
}

func (f *fakeInactUsage) SubscriptionTraffic(context.Context, time.Time, time.Time) (map[uuid.UUID]int64, bool, error) {
	return f.bytes, !f.short, nil
}

type fakeInactNotifier struct {
	mu   sync.Mutex
	sent []InactivityNotice
}

func (f *fakeInactNotifier) Inactivity(_ context.Context, n InactivityNotice) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, n)
	return nil
}

func (f *fakeInactNotifier) of(id uuid.UUID) []InactivityNotice {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []InactivityNotice
	for _, n := range f.sent {
		if n.SubscriptionID == id {
			out = append(out, n)
		}
	}
	return out
}

// pauseState 读一份订阅的暂停来源（没暂停为空串）与是否已预告。
func pauseState(t *testing.T, e *env, ctx context.Context, id uuid.UUID) (string, bool) {
	t.Helper()
	var by *string
	var warned *time.Time
	if err := e.row(ctx, `SELECT paused_by, inactivity_warned_at FROM subscriptions WHERE id = ?`, id).Scan(&by, &warned); err != nil {
		t.Fatal(err)
	}
	if by == nil {
		return "", warned != nil
	}
	return *by, warned != nil
}

func TestInactivityPauseFlowPG(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	st := &fakeInactSettings{p: settingssvc.InactivityPause{Enabled: true, Days: 15, ThresholdMB: 100}}
	usage := &fakeInactUsage{bytes: map[uuid.UUID]int64{sub.ID: 50 << 20}}
	nt := &fakeInactNotifier{}
	de.svc.UseInactivity(st, usage, nt)

	// 刚开不到一个窗口：不预告
	if _, err := de.svc.RunInactivityPause(ctx); err != nil {
		t.Fatal(err)
	}
	if by, warned := pauseState(t, de.env, ctx, sub.ID); by != "" || warned {
		t.Fatalf("新订阅不该被预告或暂停: by=%q warned=%v", by, warned)
	}

	// 满窗口、用量 50MB < 100MB，但流量数据没覆盖整个窗口（保留期清掉了）：缺的不能当 0，不预告
	de.exec(t, ctx, `UPDATE subscriptions SET created_at = now() - interval '20 days' WHERE id = ?`, sub.ID)
	usage.short = true
	if _, err := de.svc.RunInactivityPause(ctx); err != nil {
		t.Fatal(err)
	}
	if by, warned := pauseState(t, de.env, ctx, sub.ID); by != "" || warned {
		t.Fatalf("数据不全不该预告或暂停: by=%q warned=%v", by, warned)
	}
	usage.short = false

	// 数据齐了：先预告，不停
	if _, err := de.svc.RunInactivityPause(ctx); err != nil {
		t.Fatal(err)
	}
	if by, warned := pauseState(t, de.env, ctx, sub.ID); by != "" || !warned {
		t.Fatalf("应只预告: by=%q warned=%v", by, warned)
	}
	if ns := nt.of(sub.ID); len(ns) != 1 || ns[0].Paused || ns[0].DaysLeft < 3 {
		t.Fatalf("预告通知: %+v", ns)
	}

	// 预告不满 3 天：再跑也不停
	if _, err := de.svc.RunInactivityPause(ctx); err != nil {
		t.Fatal(err)
	}
	if by, _ := pauseState(t, de.env, ctx, sub.ID); by != "" {
		t.Fatalf("预告不满 3 天不该停: %q", by)
	}

	// 预告满 3 天：系统暂停，发暂停通知
	de.exec(t, ctx, `UPDATE subscriptions SET inactivity_warned_at = now() - interval '4 days' WHERE id = ?`, sub.ID)
	if _, err := de.svc.RunInactivityPause(ctx); err != nil {
		t.Fatal(err)
	}
	if by, _ := pauseState(t, de.env, ctx, sub.ID); by != PausedBySystem {
		t.Fatalf("应被系统暂停: %q", by)
	}
	if ns := nt.of(sub.ID); len(ns) != 2 || !ns[1].Paused {
		t.Fatalf("暂停通知: %+v", ns)
	}

	// 暂停中拉取：回提示（Expired 形状）、不给续费页、记 paused
	res, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("暂停中拉取: %v", err)
	}
	if !res.Expired || res.WebPageURL != "" {
		t.Fatalf("暂停提示: expired=%v url=%q", res.Expired, res.WebPageURL)
	}
	if de.fetchLogs(t, ctx, &sub.ID, FetchPaused) != 1 {
		t.Fatal("paused 日志条数")
	}

	// 用户自助恢复系统暂停：恢复后能拉，判定重新计时
	if err := de.svc.MyResume(userCtx(ctx, user), sub.ID); err != nil {
		t.Fatalf("自助恢复: %v", err)
	}
	if by, warned := pauseState(t, de.env, ctx, sub.ID); by != "" || warned {
		t.Fatalf("恢复后: by=%q warned=%v", by, warned)
	}
	if res, err := pull(de, ctx, token, testPrefix); err != nil || res.Expired {
		t.Fatalf("恢复后拉取: expired=%v err=%v", res.Expired, err)
	}
	if _, err := de.svc.RunInactivityPause(ctx); err != nil {
		t.Fatal(err)
	}
	if _, warned := pauseState(t, de.env, ctx, sub.ID); warned {
		t.Fatal("恢复后重新计时，不该马上预告")
	}
}

func TestInactivityManualPauseRightsPG(t *testing.T) {
	de, ctx, user, sub, _ := setupPull(t)
	de.svc.UseInactivity(&fakeInactSettings{p: settingssvc.DefaultInactivityPause()}, &fakeInactUsage{}, &fakeInactNotifier{})
	admin := newUser(t, de.env, ctx)
	actx := adminCtx(ctx, admin)

	if err := de.svc.AdminPause(actx, sub.ID); err != nil {
		t.Fatalf("后台暂停: %v", err)
	}
	if err := de.svc.AdminPause(actx, sub.ID); err == nil {
		t.Fatal("重复暂停应回 409")
	}
	// 用户端不能停后台，也不能恢复后台停的
	if err := de.svc.AdminPause(userCtx(ctx, user), sub.ID); err == nil {
		t.Fatal("用户端调后台暂停应被拒")
	}
	if err := de.svc.MyResume(userCtx(ctx, user), sub.ID); !errors.Is(err, ErrNotPaused) {
		t.Fatalf("用户恢复后台暂停应拒: %v", err)
	}
	n, err := de.svc.AdminResume(actx, []uuid.UUID{sub.ID})
	if err != nil || n != 1 {
		t.Fatalf("后台恢复: n=%d err=%v", n, err)
	}
	if by, _ := pauseState(t, de.env, ctx, sub.ID); by != "" {
		t.Fatalf("恢复后仍暂停: %q", by)
	}
	// 别人恢复不了不是自己的订阅
	other := newUser(t, de.env, ctx)
	if err := de.svc.AdminPause(actx, sub.ID); err != nil {
		t.Fatal(err)
	}
	if err := de.svc.MyResume(userCtx(ctx, other), sub.ID); err == nil {
		t.Fatal("别人的订阅不该能恢复")
	}
	page, err := de.svc.AdminPausedList(actx, PausedByAdmin, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range page.Items {
		found = found || it.ID == sub.ID
	}
	if !found {
		t.Fatal("已暂停列表里没有这份")
	}
}

func TestInactivityExemptAndRenewPG(t *testing.T) {
	de, ctx, user, sub, _ := setupPull(t)
	st := &fakeInactSettings{p: settingssvc.InactivityPause{Enabled: true, Days: 15, ThresholdMB: 100}}
	nt := &fakeInactNotifier{}
	de.svc.UseInactivity(st, &fakeInactUsage{}, nt)
	admin := newUser(t, de.env, ctx)
	actx := adminCtx(ctx, admin)
	de.exec(t, ctx, `UPDATE subscriptions SET created_at = now() - interval '30 days' WHERE id = ?`, sub.ID)

	// 豁免：不预告不暂停
	if err := de.svc.SetInactivityExempt(actx, sub.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := de.svc.RunInactivityPause(ctx); err != nil {
		t.Fatal(err)
	}
	if by, warned := pauseState(t, de.env, ctx, sub.ID); by != "" || warned {
		t.Fatalf("豁免的不该动: by=%q warned=%v", by, warned)
	}
	if err := de.svc.SetInactivityExempt(userCtx(ctx, user), sub.ID, false); err == nil {
		t.Fatal("用户端不能改豁免")
	}

	// 取消豁免后被系统停；续费 = 重新开始用，解除系统暂停
	if err := de.svc.SetInactivityExempt(actx, sub.ID, false); err != nil {
		t.Fatal(err)
	}
	de.exec(t, ctx, `UPDATE subscriptions SET paused_at = now(), paused_by = 'system' WHERE id = ?`, sub.ID)
	if _, err := de.svc.Renew(ctx, Renewal{
		SubscriptionID: sub.ID, UserID: user, Price: monthly(), PaidAt: time.Now(),
		Actor: Actor{Kind: ActorSystem}, Source: "order",
	}); err != nil {
		t.Fatalf("续费: %v", err)
	}
	if by, _ := pauseState(t, de.env, ctx, sub.ID); by != "" {
		t.Fatalf("续费后应解除系统暂停: %q", by)
	}
}

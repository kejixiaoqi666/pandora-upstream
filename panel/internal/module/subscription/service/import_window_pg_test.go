package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 订阅导入限时（import_window.go、pull.go 的 importGuarded）。

func pullAs(de *deliveryEnv, ctx context.Context, token, pandoraTypes string) error {
	_, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token, PandoraTypes: pandoraTypes})
	return err
}

func importOpenUntil(t *testing.T, de *deliveryEnv, ctx context.Context, subID uuid.UUID) *time.Time {
	t.Helper()
	var until *time.Time
	if err := de.env.row(ctx, `SELECT import_open_until FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, subID).Scan(&until); err != nil {
		t.Fatalf("读 import_open_until: %v", err)
	}
	return until
}

func TestImportGuardOffPullsAsBefore(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	if err := pullAs(de, ctx, token, ""); err != nil {
		t.Fatalf("开关关着应照常拉取: %v", err)
	}
	w, err := de.svc.MyOpenImport(userCtx(ctx, user), sub.ID)
	if err != nil || w.Guarded() || w.OpenUntil != nil {
		t.Fatalf("开关关着开窗应什么都不做: %+v %v", w, err)
	}
	if importOpenUntil(t, de, ctx, sub.ID) != nil {
		t.Fatal("开关关着不应写窗口")
	}
}

func TestImportGuardWindowMode(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	de.settings.setGuard(settingssvc.ImportGuardWindow, 5)

	// 没开窗：第三方客户端拉不到（伪装 404），日志记 import_closed
	if err := pullAs(de, ctx, token, ""); !errors.Is(err, ErrImportClosed) {
		t.Fatalf("窗口关着应拒: %v", err)
	}
	if de.fetchLogs(t, ctx, &sub.ID, FetchImportClosed) != 1 {
		t.Fatal("应记一条 import_closed")
	}
	// 浏览器打开导入页同样伪装 404（评审 1：不能借导入页确认订阅存在、看到套餐与用量）
	if _, err := de.svc.ImportPage(ctx, ImportRequest{Prefix: testPrefix, Token: token}); !errors.Is(err, ErrImportClosed) {
		t.Fatalf("窗口关着导入页应拒: %v", err)
	}
	// 窗外拒绝与猜令牌区分开（评审 2：handler 靠它不进猜令牌检测）
	if errors.Is(ErrImportClosed, ErrPullDenied) {
		t.Fatal("ErrImportClosed 不能被当成 ErrPullDenied")
	}
	// 自家客户端（带 X-Pandora-Core-Types）不受影响
	if err := pullAs(de, ctx, token, "hy3"); err != nil {
		t.Fatalf("自家客户端应照常拉取: %v", err)
	}

	w, err := de.svc.MyOpenImport(userCtx(ctx, user), sub.ID)
	if err != nil || !w.Guarded() || w.OpenUntil == nil {
		t.Fatalf("开窗: %+v %v", w, err)
	}
	// 窗口内导入页能打开，且不消耗窗口；后台「客户端下载」填的地址随页面下发（零售导入页）
	de.svc.settings = downloadsSite{apps: testDownloads}
	if v, err := de.svc.ImportPage(ctx, ImportRequest{Prefix: testPrefix, Token: token}); err != nil || len(v.Downloads) != 1 || v.Downloads[0] != testDownloads[0] {
		t.Fatalf("窗口内导入页应能打开、带后台填的下载地址: %+v %v", v.Downloads, err)
	}
	// 窗口内可多次拉取
	for i := 0; i < 2; i++ {
		if err := pullAs(de, ctx, token, ""); err != nil {
			t.Fatalf("窗口内第 %d 次拉取: %v", i+1, err)
		}
	}
	// 过时关窗（把窗口改到过去），链接与节点身份不变
	var proxyBefore uuid.UUID
	if err := de.env.row(ctx, `SELECT proxy_uuid FROM subscriptions WHERE id = ?`, sub.ID).Scan(&proxyBefore); err != nil {
		t.Fatal(err)
	}
	de.exec(t, ctx, `UPDATE subscription_credentials SET import_open_until = now() - interval '1 minute' WHERE subscription_id = ?`, sub.ID)
	if err := pullAs(de, ctx, token, ""); !errors.Is(err, ErrImportClosed) {
		t.Fatalf("窗口过时应拒: %v", err)
	}
	var proxyAfter uuid.UUID
	if err := de.env.row(ctx, `SELECT proxy_uuid FROM subscriptions WHERE id = ?`, sub.ID).Scan(&proxyAfter); err != nil {
		t.Fatal(err)
	}
	if proxyBefore != proxyAfter || de.tokenOf(t, ctx, sub.ID) != token {
		t.Fatal("关导入不应换链接或节点身份")
	}
}

func TestImportGuardFirstMode(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	de.settings.setGuard(settingssvc.ImportGuardFirst, 5)
	if _, err := de.svc.MyOpenImport(userCtx(ctx, user), sub.ID); err != nil {
		t.Fatal(err)
	}
	if err := pullAs(de, ctx, token, ""); err != nil {
		t.Fatalf("窗口内第一次导入: %v", err)
	}
	if importOpenUntil(t, de, ctx, sub.ID) != nil {
		t.Fatal("导入一次后窗口应清空")
	}
	if err := pullAs(de, ctx, token, ""); !errors.Is(err, ErrImportClosed) {
		t.Fatalf("导入一次后再拉应拒: %v", err)
	}
	// 再点一次又能导入
	if _, err := de.svc.MyOpenImport(userCtx(ctx, user), sub.ID); err != nil {
		t.Fatal(err)
	}
	if err := pullAs(de, ctx, token, ""); err != nil {
		t.Fatalf("重新开窗后导入: %v", err)
	}
}

func TestImportGuardBlocksSelfRotate(t *testing.T) {
	de, ctx, user, sub, _ := setupPull(t)
	de.settings.setGuard(settingssvc.ImportGuardWindow, 5)
	_, err := de.svc.MyRotate(userCtx(ctx, user), sub.ID)
	if !errors.Is(err, ErrRotateImportGuard) {
		t.Fatalf("限时开着时自助换链接应 409: %v", err)
	}
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.Conflict {
		t.Fatalf("错误码: %v", err)
	}
	// 关掉后照常能换
	de.settings.setGuard(settingssvc.ImportGuardOff, 5)
	if _, err := de.svc.MyRotate(userCtx(ctx, user), sub.ID); err != nil {
		t.Fatalf("关掉后换链接: %v", err)
	}
}

func TestImportGuardOpenNotOwner(t *testing.T) {
	de, ctx, _, sub, _ := setupPull(t)
	de.settings.setGuard(settingssvc.ImportGuardWindow, 5)
	other := newUser(t, de.env, ctx)
	if _, err := de.svc.MyOpenImport(userCtx(ctx, other), sub.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人的订阅应 404: %v", err)
	}
}

// 导入页的均速线：和用量同一行配额，按这一期的起止算；一次性（total 行没有周期末）、不限量、订阅已到期为 0
func TestImportPageTimeLeft(t *testing.T) {
	de, ctx, _, sub, token := setupPull(t)
	left := func() float64 {
		t.Helper()
		v, err := de.svc.ImportPage(ctx, ImportRequest{Prefix: testPrefix, Token: token})
		if err != nil {
			t.Fatal(err)
		}
		return v.TimeLeft
	}
	// 本期 30 天过了 10 天；订阅到期日在 90 天后，不影响
	de.exec(t, ctx, `UPDATE subscriptions SET current_period_end = now() + interval '90 days' WHERE id = ?`, sub.ID)
	de.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '10 days', period_end = now() + interval '20 days' WHERE subscription_id = ?`, sub.ID)
	if got := left(); got < 0.66 || got > 0.67 {
		t.Fatalf("本期应还剩约 2/3，得到 %v", got)
	}
	de.exec(t, ctx, `UPDATE quota_balances SET limit_value = NULL WHERE subscription_id = ?`, sub.ID)
	if got := left(); got != 0 {
		t.Fatalf("不限量不该有均速线，得到 %v", got)
	}
	de.exec(t, ctx, `UPDATE quota_balances SET limit_value = ?, period = 'total', period_end = NULL WHERE subscription_id = ?`, 10*gib, sub.ID)
	if got := left(); got != 0 {
		t.Fatalf("一次性套餐不该有均速线，得到 %v", got)
	}
}

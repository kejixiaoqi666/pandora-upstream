package service

// 分销订阅的待激活与第一次拉取激活：压了 40 天的库存（占位期末早已过去）照样算生效、不被到期扫描改掉、不进名单；
// 浏览器与链接预览机器人拉不算第一次使用；订阅客户端第一次拉时周期与配额窗口整体平移到那一刻，写 first_use 事件、通知名单；
// 用户端、按属主取订阅的零售路径都看不见它；配置名是分销商品牌名，没有导入页。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

// inServing 报告这份订阅在不在节点名单的那条 SQL 里（repo.ServingSubscriptions，不带管理员）。
func inServing(t *testing.T, e *env, ctx context.Context, subID uuid.UUID) bool {
	t.Helper()
	rows, err := e.svc.repo.ServingSubscriptions(ctx, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == subID {
			return true
		}
	}
	return false
}

type fakeBrands struct {
	name, telegram string
	intro, about   string
	lines          []string
}

func (f fakeBrands) Brand(context.Context, uuid.UUID) (ResellerBrand, error) {
	return ResellerBrand{Name: f.name, CustomLines: f.lines, Intro: f.intro, About: f.about}, nil
}

func (f fakeBrands) TelegramURL(context.Context, uuid.UUID) (string, error) { return f.telegram, nil }

func TestResellerPendingActivatesOnFirstPull(t *testing.T) {
	de := newDeliveryEnv(t, true)
	de.svc.UseResellerBrands(fakeBrands{name: "星河加速", telegram: "https://t.me/+ResellerGrp"})
	base := de.txCtx()
	ctx := pullCtx(base, "198.51.100.7", "clash-verge/v2.5.8")
	user := newUser(t, de.env, ctx)
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	sub, err := de.svc.Provision(ctx, Provision{
		UserID: user, PlanID: planID, PlanVersionID: versionID,
		Price: monthly(), Label: "订单 8812", Actor: Actor{Kind: ActorSystem}, Reseller: true,
	})
	if err != nil {
		t.Fatalf("开分销订阅: %v", err)
	}
	if !sub.Reseller || !sub.ActivationPending {
		t.Fatalf("开出来应是待激活的分销订阅: %+v", sub)
	}
	length := sub.PeriodEnd.Sub(sub.PeriodStart)
	// 占位期末还在未来时也不进名单：只因为待激活
	if inServing(t, de.env, ctx, sub.ID) {
		t.Fatal("待激活不该进节点名单")
	}
	// 库存压了 40 天：占位窗口整体往回挪，期末早已过去
	de.exec(t, ctx, `UPDATE subscriptions SET current_period_start = current_period_start - make_interval(days => 40),
	                 current_period_end = current_period_end - make_interval(days => 40) WHERE id = ?`, sub.ID)
	de.exec(t, ctx, `UPDATE quota_balances SET period_start = period_start - make_interval(days => 40),
	                 period_end = period_end - make_interval(days => 40) WHERE subscription_id = ?`, sub.ID)

	got, err := de.svc.Get(ctx, sub.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st := got.StateAt(time.Now()); st != StateLive {
		t.Fatalf("待激活压了 40 天应仍算生效，got %s", st)
	}
	// 零售路径（按属主取）看不见
	if _, err := de.svc.Get(ctx, sub.ID, &user); !errors.Is(err, ErrNotFound) {
		t.Fatalf("按属主取分销订阅应回 ErrNotFound，got %v", err)
	}
	mine, err := de.svc.ByUser(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine.Subscriptions) != 0 {
		t.Fatalf("ByUser 不该含分销订阅: %d 份", len(mine.Subscriptions))
	}
	// 到期扫描不碰它
	if _, err := de.svc.ExpireDue(ctx); err != nil {
		t.Fatal(err)
	}
	var status string
	var pending bool
	if err := de.row(ctx, `SELECT status, activation_pending FROM subscriptions WHERE id = ?`, sub.ID).Scan(&status, &pending); err != nil {
		t.Fatal(err)
	}
	if status != StatusActive || !pending {
		t.Fatalf("到期扫描后应仍是 active 待激活: status=%s pending=%v", status, pending)
	}

	token := de.tokenOf(t, ctx, sub.ID)
	// 浏览器、链接预览机器人拉：不激活
	for _, ua := range []string{"Mozilla/5.0 (Windows NT 10.0) Chrome/130.0", "TelegramBot (like TwitterBot)"} {
		if _, err := de.svc.Pull(pullCtx(base, "198.51.100.8", ua), PullRequest{Prefix: testPrefix, Token: token}); err != nil {
			t.Fatalf("%s 拉取: %v", ua, err)
		}
	}
	if err := de.row(ctx, `SELECT activation_pending FROM subscriptions WHERE id = ?`, sub.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if !pending {
		t.Fatal("浏览器或预览机器人拉取不该激活")
	}
	// 没配分销专用域名组：导入页按不存在处理（不能回落主域名）
	if _, err := de.svc.ImportPage(ctx, ImportRequest{Prefix: testPrefix, Token: token}); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("没配分销域名时导入页应伪装 404，got %v", err)
	}
	if _, err := de.svc.AdminSaveDomainConfig(adminCtx(ctx, uuid.New()), []DomainGroupInput{
		{Name: "分销", IsReseller: true, Domains: []Domain{{BaseURL: "https://reseller-sub.example.test", Weight: 1}}},
	}); err != nil {
		t.Fatal(err)
	}
	// 站点也配了导入页的群链接：分销导入页只用分销商自己的，不回落站点的（不露站点）
	de.useExtras(settingssvc.SubscriptionExtras{ImportTelegramURL: "https://t.me/site_group", ImportShortlinkURL: "https://short.example.test/"})
	// 导入页（11-14 起分销订阅也有，不露站点）：打开不算第一次使用，仍待激活；到期写「第一次更新后开始计时」
	v, err := de.svc.ImportPage(ctx, ImportRequest{Prefix: testPrefix, Token: token})
	if err != nil || !v.Pending || v.ExpireText != resellerPendingExpireText {
		t.Fatalf("分销订阅导入页：%+v %v", v, err)
	}
	if v.TelegramURL != "https://t.me/+ResellerGrp" || v.ShortlinkURL != "" {
		t.Fatalf("分销导入页应用分销商的群链接、不带站点的短链：tg=%q shortlink=%q", v.TelegramURL, v.ShortlinkURL)
	}
	if v.Intro != "" || v.About != "" {
		t.Fatalf("分销商没写简介介绍时导入页不该有：%q %q", v.Intro, v.About)
	}
	de.svc.UseResellerBrands(fakeBrands{name: "星河加速", intro: "稳定好用", about: "售后找客服"})
	if v, err := de.svc.ImportPage(ctx, ImportRequest{Prefix: testPrefix, Token: token}); err != nil || v.TelegramURL != "" || v.Intro != "稳定好用" || v.About != "售后找客服" {
		t.Fatalf("分销商没填群链接时不该回落站点的、简介介绍照分销商的：%+v %v", v, err)
	}
	de.svc.UseResellerBrands(fakeBrands{name: "星河加速", telegram: "https://t.me/+ResellerGrp"})
	if err := de.row(ctx, `SELECT activation_pending FROM subscriptions WHERE id = ?`, sub.ID).Scan(&pending); err != nil || !pending {
		t.Fatalf("打开导入页不该激活：pending=%v %v", pending, err)
	}

	before := time.Now()
	res, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("客户端第一次拉取: %v", err)
	}
	after := time.Now()
	if res.ContentDisposition != render.ContentDisposition("星河加速") {
		t.Fatalf("配置名应是品牌名: %s", res.ContentDisposition)
	}
	if res.Expired {
		t.Fatal("第一次拉取不该是过期提示")
	}
	var start, end, qStart time.Time
	if err := de.row(ctx, `SELECT current_period_start, current_period_end, activation_pending FROM subscriptions WHERE id = ?`, sub.ID).
		Scan(&start, &end, &pending); err != nil {
		t.Fatal(err)
	}
	if pending || start.Before(before.Add(-time.Second)) || start.After(after.Add(time.Second)) {
		t.Fatalf("激活后周期应从拉取那一刻起: start=%s pending=%v", start, pending)
	}
	if d := end.Sub(start) - length; d < -time.Second || d > time.Second {
		t.Fatalf("周期长度应不变: got %s want %s", end.Sub(start), length)
	}
	if res.Userinfo.Expire != end.Unix() {
		t.Fatalf("响应里的到期应是激活后的期末: %d want %d", res.Userinfo.Expire, end.Unix())
	}
	if err := de.row(ctx, `SELECT period_start FROM quota_balances WHERE subscription_id = ? AND metric = ? AND period = ?`,
		sub.ID, MetricTraffic, PeriodCycle).Scan(&qStart); err != nil {
		t.Fatal(err)
	}
	if !qStart.Equal(start) {
		t.Fatalf("配额窗口应一起平移: quota start=%s sub start=%s", qStart, start)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_events WHERE subscription_id = ? AND event_type = 'first_use'`, sub.ID); n != 1 {
		t.Fatalf("first_use 事件应有 1 条，got %d", n)
	}
	// 名单通知走提交后钩子，TxCtx 里不跑；这里核对激活后进了节点名单的那条 SQL
	if !inServing(t, de.env, ctx, sub.ID) {
		t.Fatal("激活后应进节点名单")
	}

	// 再拉一次：已激活，不再平移、不再写事件
	if _, err := pull(de, ctx, token, testPrefix); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_events WHERE subscription_id = ? AND event_type = 'first_use'`, sub.ID); n != 1 {
		t.Fatalf("第二次拉取不该再激活，first_use 有 %d 条", n)
	}
}

// 待激活期间续费接在占位期末之后（不按「已过期」从现在重开）；零售续费碰不到分销订阅。
func TestResellerRenewWhilePending(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	sub, err := e.svc.Provision(ctx, Provision{
		UserID: user, PlanID: planID, PlanVersionID: versionID,
		Price: monthly(), Actor: Actor{Kind: ActorSystem}, Reseller: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, ctx, `UPDATE subscriptions SET current_period_start = current_period_start - make_interval(days => 40),
	                current_period_end = current_period_end - make_interval(days => 40) WHERE id = ?`, sub.ID)
	got, err := e.svc.Get(ctx, sub.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	renewal := Renewal{SubscriptionID: sub.ID, UserID: user, Price: monthly(), PaidAt: time.Now(), Actor: Actor{Kind: ActorPayment}, Source: "order"}
	if _, err := e.svc.Renew(ctx, renewal); !errors.Is(err, ErrNotFound) {
		t.Fatalf("零售续费不该碰到分销订阅，got %v", err)
	}
	renewal.Reseller = true
	res, err := e.svc.Renew(ctx, renewal)
	if err != nil {
		t.Fatalf("分销续费: %v", err)
	}
	if res.Restarted || !res.PreviousEnd.Equal(got.PeriodEnd) {
		t.Fatalf("待激活续费应接在占位期末之后: %+v (占位期末 %s)", res, got.PeriodEnd)
	}
	if want := PeriodEndFor(got.PeriodEnd, monthly()); !res.PeriodEnd.Equal(want) {
		t.Fatalf("新期末 %s want %s", res.PeriodEnd, want)
	}
}

// 分销商的自定义线路写进客户端拿到的配置：信息节点开关关着也有，零售订阅没有；改了线路 ETag 跟着变（客户端不会停在旧的上）。
func TestResellerCustomLinesInPull(t *testing.T) {
	de, ctx, _, sub, token := setupPull(t)
	de.useExtras(settingssvc.SubscriptionExtras{})
	de.svc.UseResellerBrands(fakeBrands{name: "星河加速", lines: []string{"官网 site.example.test", "TG 群 @demo_group"}})
	retail, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(retail.Body), "官网 site.example.test") {
		t.Fatalf("零售订阅不该带分销商的自定义线路：%s", retail.Body)
	}

	de.exec(t, ctx, `UPDATE subscriptions SET reseller = true WHERE id = ?`, sub.ID)
	if _, err := de.svc.AdminSaveDomainConfig(adminCtx(ctx, uuid.New()), []DomainGroupInput{
		{Name: "分销", IsReseller: true, Domains: []Domain{{BaseURL: "https://reseller-sub.example.test", Weight: 1}}},
	}); err != nil {
		t.Fatal(err)
	}
	first, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	body := string(first.Body)
	if !strings.Contains(body, `"官网 site.example.test"`) || !strings.Contains(body, `"TG 群 @demo_group"`) {
		t.Fatalf("分销订阅应带自定义线路（信息节点关着也带）：%s", body)
	}
	if !strings.Contains(body, "香港 01") {
		t.Fatalf("真实线路应照常下发：%s", body)
	}

	de.svc.UseResellerBrands(fakeBrands{name: "星河加速", lines: []string{"官网 new.example.test"}})
	second, err := de.svc.Pull(ctx, PullRequest{Prefix: testPrefix, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if second.ETag == first.ETag || !strings.Contains(string(second.Body), "官网 new.example.test") {
		t.Fatalf("改了自定义线路 ETag 应变：%q → %q", first.ETag, second.ETag)
	}
}

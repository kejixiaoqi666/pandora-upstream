package service

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/dns/dnsmessage"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// TestPullGrantOnlyPG：订阅过期（含续费窗口已关）但绑着有效独立节点授权时，原链接照常拉、只带 GrantOnly 查线路；
// 冻住的流量用完或授权收回后回到原判定（窗口内是到期提示，窗口关了伪装 404）；能不能拉与名单同一个判断。
func TestPullGrantOnlyPG(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	gn := &fakeGrantNodes{names: map[uuid.UUID]string{}, deleted: map[uuid.UUID]string{}}
	de.svc.UseGrantNodes(gn)
	node := grantNode(t, de.env, ctx, gn, "own-node")
	admin := adminCtx(ctx, newUser(t, de.env, ctx))
	exp := time.Now().Add(24 * time.Hour)
	g, err := de.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: user, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	last := func() NodeQuery {
		de.nodes.mu.Lock()
		defer de.nodes.mu.Unlock()
		return de.nodes.queries[len(de.nodes.queries)-1]
	}

	// 生效中的订阅：照常，不是 GrantOnly
	if res, err := pull(de, ctx, token, testPrefix); err != nil || res.Expired || last().GrantOnly {
		t.Fatalf("生效中应照常拉：%+v %v grantOnly=%v", res.Expired, err, last().GrantOnly)
	}

	// 订阅过期、窗口还开：有授权 → 正常下发，只给授权节点
	de.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '31 days', current_period_end = now() - interval '1 day' WHERE id = ?`, sub.ID)
	if res, err := pull(de, ctx, token, testPrefix); err != nil || res.Expired || !last().GrantOnly {
		t.Fatalf("过期但有授权应正常下发且 GrantOnly：expired=%v err=%v grantOnly=%v", res.Expired, err, last().GrantOnly)
	}

	// 续费窗口已关：有授权照样下发
	de.exec(t, ctx, `UPDATE subscriptions SET renewal_closed_at = now() WHERE id = ?`, sub.ID)
	if res, err := pull(de, ctx, token, testPrefix); err != nil || res.Expired || !last().GrantOnly {
		t.Fatalf("窗口已关但有授权应正常下发：expired=%v err=%v", res.Expired, err)
	}

	// 窗口已关、冻住的流量用完：名单不放行，拉取也拒（与名单同一个判断，待拍板第 97 项）
	setConsumed(t, de.env, ctx, sub.ID, MetricTraffic, PeriodCycle, 10*gib)
	if _, err := pull(de, ctx, token, testPrefix); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("窗口已关、流量用完应拒绝，得 %v", err)
	}
	setConsumed(t, de.env, ctx, sub.ID, MetricTraffic, PeriodCycle, 0)

	// 授权收回：窗口关了，回到伪装 404
	if err := de.svc.RevokeNodeGrant(admin, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pull(de, ctx, token, testPrefix); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("授权收回、窗口已关应拒绝，得 %v", err)
	}
}

// TestGrantOnlyAfterWindowCloseServesUntilExhaustedPG：买了独立节点，订阅关窗不影响它（待拍板第 97 项，Puck 代定 B）。
// 同一份订阅走真实的到期扫描关窗：绑着生效授权的不吊销链接；名单里有它（grant_only）、拉取能拉、按它的 UID 扣量照常；
// 冻住的流量用完后名单摘掉、拉取被拒。
func TestGrantOnlyAfterWindowCloseServesUntilExhaustedPG(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	gn := &fakeGrantNodes{names: map[uuid.UUID]string{}, deleted: map[uuid.UUID]string{}}
	de.svc.UseGrantNodes(gn)
	node := grantNode(t, de.env, ctx, gn, "own-node")
	admin := adminCtx(ctx, newUser(t, de.env, ctx))
	exp := time.Now().Add(72 * time.Hour)
	if _, err := de.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: user, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	// 过期 31 天（过了续费窗口），冻住的那一期用了 1 GiB（上限 10 GiB）
	de.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '61 days',
		current_period_end = now() - interval '31 days' WHERE id = ?`, sub.ID)
	de.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '61 days', period_end = now() - interval '31 days'
		WHERE subscription_id = ?`, sub.ID)
	setConsumed(t, de.env, ctx, sub.ID, MetricTraffic, PeriodCycle, gib)
	if _, err := de.svc.ExpireDue(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscriptions WHERE id = ? AND renewal_closed_at IS NOT NULL`, sub.ID); n != 1 {
		t.Fatal("到期扫描应已关窗")
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, sub.ID); n != 1 {
		t.Fatalf("绑着生效授权的订阅关窗不吊销链接，有效凭据 %d 条", n)
	}
	inRoster := func() bool {
		t.Helper()
		list, err := de.svc.ServingSubscriptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		r, ok := servingByID(list)[sub.ID]
		return ok && r.GrantOnly
	}
	if !inRoster() {
		t.Fatal("关窗后有授权、流量没用完，名单里应有它（grant_only）")
	}
	if _, err := pull(de, ctx, token, testPrefix); err != nil {
		t.Fatalf("关窗后有授权、流量没用完，拉取应能拉：%v", err)
	}
	uid, _, _ := subNodeFields(t, de.env, ctx, sub.ID)
	if got := chargeOK(t, de.env, ctx, TrafficCharge{UID: uid, Bytes: 2 * gib}); got[uid] != sub.ID {
		t.Fatalf("扣量应落到这份订阅：%v", got)
	}
	var consumed int64
	if err := de.row(ctx, `SELECT consumed FROM quota_balances WHERE subscription_id = ? AND metric = ? AND period = ?`,
		sub.ID, MetricTraffic, PeriodCycle).Scan(&consumed); err != nil || consumed != 3*gib {
		t.Fatalf("冻住的那一期应恰好加 2 GiB：%d %v", consumed, err)
	}

	// 冻住的流量用完：名单摘掉、拉取被拒
	chargeOK(t, de.env, ctx, TrafficCharge{UID: uid, Bytes: 7 * gib})
	if inRoster() {
		t.Fatal("冻住的流量用完后应出名单")
	}
	if _, err := pull(de, ctx, token, testPrefix); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("冻住的流量用完后拉取应被拒，得 %v", err)
	}
}

// TestPausedGrantOnlyStaysPausedPG：后台暂停的订阅过期后只剩独立节点授权（本该是 pullGrantOnly），
// 原链接仍只回暂停提示、不查真实线路；私有 DoH 同样拒绝（PR 评审回归：暂停判断原先只拦 pullLive）。
func TestPausedGrantOnlyStaysPausedPG(t *testing.T) {
	de, ctx, user, sub, token := setupPull(t)
	de.svc.UseInactivity(&fakeInactSettings{p: settingssvc.DefaultInactivityPause()}, &fakeInactUsage{}, &fakeInactNotifier{})
	gn := &fakeGrantNodes{names: map[uuid.UUID]string{}, deleted: map[uuid.UUID]string{}}
	de.svc.UseGrantNodes(gn)
	node := grantNode(t, de.env, ctx, gn, "own-node")
	admin := adminCtx(ctx, newUser(t, de.env, ctx))
	exp := time.Now().Add(24 * time.Hour)
	if _, err := de.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: user, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	// 订阅生效时后台暂停，之后到期
	if err := de.svc.AdminPause(admin, sub.ID); err != nil {
		t.Fatalf("后台暂停: %v", err)
	}
	de.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '31 days', current_period_end = now() - interval '1 day' WHERE id = ?`, sub.ID)
	queries := func() int {
		de.nodes.mu.Lock()
		defer de.nodes.mu.Unlock()
		return len(de.nodes.queries)
	}
	before := queries()
	res, err := pull(de, ctx, token, testPrefix)
	if err != nil {
		t.Fatalf("暂停中拉取: %v", err)
	}
	if !res.Expired || queries() != before {
		t.Fatalf("暂停的订阅过期后只剩授权，仍应只回暂停提示、不查线路：expired=%v 线路查询 %d→%d", res.Expired, before, queries())
	}
	if de.fetchLogs(t, ctx, &sub.ID, FetchPaused) != 1 {
		t.Fatal("应记一条 paused 拉取日志")
	}
	if _, err := de.svc.ResolveDoH(ctx, DoHRequest{Prefix: testPrefix, Token: token, Msg: dnsQuery(t, "cdn.example.org.", dnsmessage.TypeA)}); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("暂停中私有 DoH 应拒绝，得 %v", err)
	}
}

package service

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

func enableAutoBan(t *testing.T, e *pgEnv, minutes int) {
	t.Helper()
	in, err := e.svc.GetSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	in.AutoBan, in.AutoBanHits, in.AutoBanMinutes = true, 5, minutes
	if _, err := e.svc.SaveSettings(e.ctx, in, ""); err != nil {
		t.Fatal(err)
	}
}

func rulesFor(t *testing.T, e *pgEnv, value string) []Rule {
	t.Helper()
	ls, _, err := e.svc.ListRules(e.ctx, RuleFilter{Q: value, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

// 自动封禁：7 天内成功拉过订阅的来源不封；没有的写一条带到期时间的 IP 拦截（来源 auto）并记审计，快照立即生效；
// 再封只把到期时间往后推；后台手加的同一条不被改动。
func TestAutoBanWritesExpiringRule(t *testing.T) {
	e := newPGEnv(t)
	useWallClock(e)
	enableAutoBan(t, e, 60)
	now := e.svc.clock()
	e.src.rows = []FetchRow{
		{At: now.Add(-48 * time.Hour), IP: "198.51.100.20", Result: "ok"},
		{At: now.Add(-time.Hour), IP: "198.51.100.21", Result: "not_found"},
	}
	if ok, err := e.svc.autoBan(e.ctx, banCandidate{src: "198.51.100.20", ip: "198.51.100.20", reason: ReasonRateIP, n: 9}); err != nil || ok {
		t.Fatalf("7 天内成功拉过的不该封：%v %v", ok, err)
	}
	if len(rulesFor(t, e, "198.51.100.20")) != 0 {
		t.Fatal("不封就不该有名单")
	}

	ok, err := e.svc.autoBan(e.ctx, banCandidate{src: "198.51.100.21", ip: "198.51.100.21", reason: ReasonTokenEnum, n: 9})
	if err != nil || !ok {
		t.Fatalf("应封：%v %v", ok, err)
	}
	ls := rulesFor(t, e, "198.51.100.21")
	if len(ls) != 1 || ls[0].Source != RuleSourceAuto || ls[0].Action != ActionDeny || ls[0].Scope != ScopeSubscription ||
		ls[0].ExpiresAt == nil || !ls[0].ExpiresAt.Equal(now.Add(time.Hour)) || !strings.Contains(ls[0].Note, "猜订阅链接") {
		t.Fatalf("名单条目不对：%+v", ls)
	}
	if d := auditData(t, e, ActionAutoBan); !strings.Contains(d, "198.51.100.21") || !strings.Contains(d, ReasonTokenEnum) {
		t.Fatalf("应写审计：%s", d)
	}
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.svc.Check(e.ctx, ScopeSubscription, "198.51.100.21", "clash", "t") != DecisionPass || len(e.svc.events) == 0 {
		t.Fatal("监控模式只记不拦，且应记一条事件")
	}
	if ev := <-e.svc.events; ev.Reason != ReasonAutoBan {
		t.Fatalf("命中原因应为 auto_ban：%+v", ev)
	}

	// 往后推：时钟走 30 分钟再封，到期时间变成 now+90 分钟
	e.svc.now = func() time.Time { return now.Add(30 * time.Minute) }
	if ok, err := e.svc.autoBan(e.ctx, banCandidate{src: "198.51.100.21", ip: "198.51.100.21", reason: ReasonRateIP, n: 6}); err != nil || !ok {
		t.Fatalf("应延长：%v %v", ok, err)
	}
	if ls := rulesFor(t, e, "198.51.100.21"); len(ls) != 1 || !ls[0].ExpiresAt.Equal(now.Add(90*time.Minute)) {
		t.Fatalf("到期时间应往后推：%+v", ls)
	}
	// 不会往前缩
	r := repo.New(testkit.DB(t))
	early := now.Add(10 * time.Minute)
	if ok, err := r.UpsertAutoBan(e.ctx, model.Rule{Scope: ScopeSubscription, Value: "198.51.100.21", Note: "x", ExpiresAt: &early}); err != nil || ok {
		t.Fatalf("更早的到期不该覆盖：%v %v", ok, err)
	}

	// 手加的永久拦截不被自动封禁改动
	if _, err := e.svc.AddRules(e.ctx, AddRulesInput{Kind: KindIP, Action: ActionDeny, Scope: ScopeSubscription, Note: "手加", Values: []string{"198.51.100.22"}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.svc.autoBan(e.ctx, banCandidate{src: "198.51.100.22", ip: "198.51.100.22", n: 9}); err != nil || ok {
		t.Fatalf("已有手加的同一条不该动：%v %v", ok, err)
	}
	if ls := rulesFor(t, e, "198.51.100.22"); len(ls) != 1 || ls[0].Source != RuleSourceManual || ls[0].ExpiresAt != nil || ls[0].Note != "手加" {
		t.Fatalf("手加的条目被改了：%+v", ls)
	}

	// 放行名单里的来源不封
	if _, err := e.svc.AddRules(e.ctx, AddRulesInput{Kind: KindIP, Action: ActionAllow, Scope: ScopeAll, Values: []string{"198.51.100.23"}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.svc.autoBan(e.ctx, banCandidate{src: "198.51.100.23", ip: "198.51.100.23", n: 9}); err != nil || ok {
		t.Fatalf("放行名单里的不该封：%v %v", ok, err)
	}

	// 不封自己：回环、内网、链路本地、运营商级 NAT 与 Tailscale（100.64/10）、基准测试网段等不是公网来源的，一律不封（与 safehttp 同一张表）
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.9", "169.254.3.4", "::1", "fe80::1", "fd00::7", "::ffff:10.1.2.3",
		"100.64.0.10", "100.100.100.100", "::ffff:100.64.0.10", "198.18.0.1", "192.0.0.9", "fd7a:115c:a1e0::1"} {
		if ok, err := e.svc.autoBan(e.ctx, banCandidate{src: ip, ip: ip, n: 9}); err != nil || ok {
			t.Fatalf("%s 不是公网来源，不该封：%v %v", ip, ok, err)
		}
	}
	// 标成「自己的机器」的网段里的来源不封
	if ok, err := r.InsertOwnSource(e.ctx, repo.OwnSourceRow{ID: uuid.New(), Prefix: "203.0.113.0/24", Note: "自家中转", CreatedAt: now}); err != nil || !ok {
		t.Fatalf("登记自家网段：%v %v", ok, err)
	}
	if ok, err := e.svc.autoBan(e.ctx, banCandidate{src: "203.0.113.50", ip: "203.0.113.50", n: 9}); err != nil || ok {
		t.Fatalf("自家网段里的来源不该封：%v %v", ok, err)
	}
	if n := len(rulesFor(t, e, "203.0.113.50")) + len(rulesFor(t, e, "10.1.2.3")); n != 0 {
		t.Fatalf("不封就不该有名单，得 %d 条", n)
	}

	// 开关关了，候选直接丢弃
	in, _ := e.svc.GetSettings(e.ctx)
	in.AutoBan = false
	if _, err := e.svc.SaveSettings(e.ctx, in, ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.svc.autoBan(e.ctx, banCandidate{src: "198.51.100.24", ip: "198.51.100.24", n: 9}); err != nil || ok {
		t.Fatalf("开关关了不该封：%v %v", ok, err)
	}
}

// 到期的名单不进快照（含手加的临时名单），每小时清理把它们删掉；永久的不动。
func TestExpiredRulesIgnoredAndPurged(t *testing.T) {
	e := newPGEnv(t)
	useWallClock(e)
	now := e.svc.clock()
	if _, err := e.svc.AddRules(e.ctx, AddRulesInput{Kind: KindIP, Action: ActionDeny, Scope: ScopeSubscription, Values: []string{"198.51.100.30"}, ExpiresMinutes: 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddRules(e.ctx, AddRulesInput{Kind: KindIP, Action: ActionDeny, Scope: ScopeSubscription, Values: []string{"198.51.100.31"}}); err != nil {
		t.Fatal(err)
	}
	ls := rulesFor(t, e, "198.51.100.30")
	if len(ls) != 1 || ls[0].ExpiresAt == nil || !ls[0].ExpiresAt.Equal(now.Add(time.Hour)) || ls[0].Source != RuleSourceManual {
		t.Fatalf("手加的临时名单应带到期时间：%+v", ls)
	}
	addr := func(s string) bool {
		a, _ := parseAddr(s)
		return e.svc.snap.Load().scopes[ScopeSubscription].ipDeny.has(a)
	}
	if !addr("198.51.100.30") || !addr("198.51.100.31") {
		t.Fatal("没到期时两条都在快照里")
	}
	e.svc.now = func() time.Time { return now.Add(61 * time.Minute) }
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	if addr("198.51.100.30") || !addr("198.51.100.31") {
		t.Fatal("到期的应出快照，永久的留着")
	}
	n, err := repo.New(testkit.DB(t)).PurgeExpiredRules(e.ctx, e.svc.clock())
	if err != nil || n != 1 {
		t.Fatalf("应清掉 1 条：%d %v", n, err)
	}
	if len(rulesFor(t, e, "198.51.100.30")) != 0 || len(rulesFor(t, e, "198.51.100.31")) != 1 {
		t.Fatal("清理只删到期的")
	}
	for _, m := range []int{-1, maxRuleMinutes + 1} {
		if _, err := e.svc.AddRules(e.ctx, AddRulesInput{Kind: KindIP, Action: ActionDeny, Scope: ScopeSubscription, Values: []string{"198.51.100.32"}, ExpiresMinutes: m}); !isCode(err, errs.ValidationFailed) {
			t.Fatalf("有效期 %d 应被拒：%v", m, err)
		}
	}
}

// 设置：新加的四项缺省关 / 0，保存往返；阈值与时长留 0 时补缺省；越界拒绝。
func TestQuotaAndAutoBanSettings(t *testing.T) {
	e := newPGEnv(t)
	st, err := e.svc.GetSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.SubDailyPullLimit != 0 || st.AutoBan || st.AutoBanHits != defaultAutoBanHits || st.AutoBanMinutes != defaultAutoBanMinutes {
		t.Fatalf("缺省应为不限额、不自动封：%+v", st)
	}
	// 站点风控装好以后只观察、不拦也不封（用户 2026-11-30 定）：模式是 monitor，按机房 / 扫描器拦截、人机验证挑战、强制 IPv4 全关
	if st.Mode != ModeMonitor || st.BlockDatacenter || st.BlockScanner || st.SiteBlockDatacenter || st.SiteBlockScanner || st.SiteChallenge || st.SiteRequireIPv4 {
		t.Fatalf("缺省应为只观察、各项拦截全关：%+v", st)
	}
	st.SubDailyPullLimit, st.AutoBan, st.AutoBanHits, st.AutoBanMinutes = 20, true, 0, 0
	got, err := e.svc.SaveSettings(e.ctx, st, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.SubDailyPullLimit != 20 || !got.AutoBan || got.AutoBanHits != defaultAutoBanHits || got.AutoBanMinutes != defaultAutoBanMinutes {
		t.Fatalf("保存往返不对：%+v", got)
	}
	snap := e.svc.snap.Load()
	if snap.dailyPullLimit != 20 || !snap.autoBan || snap.autoBanFor != time.Duration(defaultAutoBanMinutes)*time.Minute {
		t.Fatalf("快照没跟上：%+v", snap)
	}
	for _, bad := range []func(*Settings){
		func(s *Settings) { s.SubDailyPullLimit = -1 },
		func(s *Settings) { s.SubDailyPullLimit = 100001 },
		func(s *Settings) { s.AutoBanHits = 4 },
		func(s *Settings) { s.AutoBanMinutes = 43201 },
	} {
		in := got
		bad(&in)
		if _, err := e.svc.SaveSettings(e.ctx, in, ""); !isCode(err, errs.ValidationFailed) {
			t.Fatalf("越界应拒：%+v %v", in, err)
		}
	}
}

// useWallClock 把服务时钟换成真实时间：名单的 created_at 由库按 now() 写，到期时间必须晚于它（库里的 CHECK）。
func useWallClock(e *pgEnv) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	e.svc.now = func() time.Time { return now }
}

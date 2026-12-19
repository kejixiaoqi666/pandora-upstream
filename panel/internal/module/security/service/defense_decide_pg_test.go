package service

// 决策引擎（defense_decide.go）的 PostgreSQL 集成测试：造小时汇总数据，跑一轮，检查规则、审计与各道限制。

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/defprofile"
	"github.com/aegispanel/nodeapi/defrules"
)

// seedScan 给一个来源造最近 3 个小时的「扫描 + 爆破 + 探测 + 回落滥用」汇总（画像应为 severe）。
func seedScan(t *testing.T, e *trafficEnv, ctx context.Context, now time.Time, server uuid.UUID, src string, events int) {
	t.Helper()
	e.mustExec(t, ctx, `
		INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
		SELECT date_trunc('hour', ?::timestamptz) - (h || ' hours')::interval, ?, ?::inet, sc, ?, 2
		  FROM generate_series(0, 2) h, unnest(ARRAY[1, 6, 8, 9]) sc
		ON CONFLICT DO NOTHING`, now, server, src, events)
}

func autoRuleCount(t *testing.T, e *trafficEnv, ctx context.Context, where string) int64 {
	t.Helper()
	return e.count(t, ctx, `SELECT count(*) FROM node_defense_rules WHERE origin = 'auto' AND `+where)
}

// 节点防御缺省关：迁移种下的开关原样不动时，再恶劣的来源也不判定、不出规则；总开关开着但 L4 关着同样跳过。
func TestDecideSkippedWhileDefenseOffByDefaultPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t) // 不调 enableDefense：就是刚装好的样子
	srv := seedTrafficServer(t, ctx, e)
	seedScan(t, e, ctx, svc.now(), srv, "203.0.113.77", 100)
	check := func(why string) {
		t.Helper()
		res, err := svc.DecideDefense(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Skipped || res.Candidates != 0 || res.Blocked != 0 || res.Proposed != 0 {
			t.Fatalf("%s：应整轮跳过，得 %+v", why, res)
		}
		if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_rules`); n != 0 {
			t.Fatalf("%s：不该出规则，得 %d 条", why, n)
		}
	}
	check("缺省（总开关 off）")
	e.mustExec(t, ctx, `UPDATE node_defense_settings SET mode = 'enforce', level4 = 'off' WHERE id`)
	check("总开关开着、L4 关着")
}

func TestDecideBlocksSevereSourcesPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	now := svc.now()
	seedScan(t, e, ctx, now, srv, "203.0.113.77", 100)
	seedScan(t, e, ctx, now, srv, "203.0.113.78", 1) // 事件总数不到 20，不做画像
	e.mustExec(t, ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
		VALUES (date_trunc('hour', ?::timestamptz), ?, '203.0.113.79', 5, 40, 1)`, now, srv) // 事件够多，但只是轻微

	if p := svc.ProfileSources(ctx, []string{"203.0.113.77"})["203.0.113.77"]; p.Band != defprofile.BandSevere {
		t.Fatalf("测试数据应是 severe：%+v", p)
	}
	res, err := svc.DecideDefense(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped || res.Candidates != 2 || res.Blocked != 1 || res.Proposed != 0 {
		t.Fatalf("%+v", res)
	}
	var row struct {
		Prefix, Origin, Status, Evidence string
		Level, Reason, Strikes, TTL      int
	}
	if err := e.row(ctx, `SELECT prefix::text, origin, status, evidence::text, level, reason, strikes, ttl_seconds FROM node_defense_rules`).
		Scan(&row.Prefix, &row.Origin, &row.Status, &row.Evidence, &row.Level, &row.Reason, &row.Strikes, &row.TTL); err != nil {
		t.Fatal(err)
	}
	if row.Prefix != "203.0.113.77/32" || row.Origin != RuleOriginAuto || row.Status != RuleStatusActive || row.Level != 4 ||
		row.Reason != RuleReasonScore || row.Strikes != 1 || row.TTL != 600 || !strings.Contains(row.Evidence, `"code": "score"`) {
		t.Fatalf("规则内容不对：%+v", row)
	}
	var by *uuid.UUID
	if err := e.row(ctx, `SELECT created_by FROM node_defense_rules`).Scan(&by); err != nil || by != nil {
		t.Fatalf("自动规则不带操作者：%v %v", by, err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ?`, ActionDefenseRuleAuto); n != 1 {
		t.Fatalf("自动规则写 1 条审计：%d", n)
	}
	b, _ := currentBundle(t, svc, ctx)
	if r, ok := findRule(b, "203.0.113.77/32"); !ok || r.Level != 4 || r.TTL != 10*time.Minute {
		t.Fatalf("自动规则应已签发：%+v", b.Rules)
	}

	// 再跑一轮：已有在途规则，不重复建
	res, err = svc.DecideDefense(ctx)
	if err != nil || res.Blocked != 0 || res.Existing != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if n := autoRuleCount(t, e, ctx, `true`); n != 1 {
		t.Fatalf("不该重复：%d", n)
	}
}

// 重犯：有效期 10 分钟 → 1 小时 → 24 小时；第 4 次再封 24 小时，并提议 L5（待确认，不下发）。
func TestDecideEscalatesAndProposesLongBanPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	t0 := svc.now()
	steps := []struct {
		advance time.Duration
		ttl     int
		strikes int
		propose bool
	}{
		{0, 600, 1, false},
		{11 * time.Minute, 3600, 2, false},
		{61 * time.Minute, 86400, 3, false},
		{24*time.Hour + time.Minute, 86400, 4, true},
	}
	at := t0
	for i, s := range steps {
		at = at.Add(s.advance)
		clockAt(svc, at)
		seedScan(t, e, ctx, at, srv, "203.0.113.77", 100)
		res, err := svc.DecideDefense(ctx)
		if err != nil || res.Blocked != 1 {
			t.Fatalf("第 %d 次：%+v %v", i+1, res, err)
		}
		if (res.Proposed == 1) != s.propose {
			t.Fatalf("第 %d 次提议情况不对：%+v", i+1, res)
		}
		var ttl, strikes, reason int
		if err := e.row(ctx, `SELECT ttl_seconds, strikes, reason FROM node_defense_rules WHERE level = 4 AND status = 'active'`).Scan(&ttl, &strikes, &reason); err != nil ||
			ttl != s.ttl || strikes != s.strikes {
			t.Fatalf("第 %d 次：ttl=%d strikes=%d，应为 %d / %d（%v）", i+1, ttl, strikes, s.ttl, s.strikes, err)
		}
		if wantReason := map[bool]int{true: RuleReasonRepeat, false: RuleReasonScore}[s.strikes > 1]; reason != wantReason {
			t.Fatalf("第 %d 次：reason=%d，重犯应记「重犯升级」、首次记「画像评分」（应为 %d）", i+1, reason, wantReason)
		}
	}
	var (
		status, origin string
		ttl            int
		exp            time.Time
	)
	if err := e.row(ctx, `SELECT status, origin, ttl_seconds, expires_at FROM node_defense_rules WHERE level = 5`).Scan(&status, &origin, &ttl, &exp); err != nil {
		t.Fatal(err)
	}
	if status != RuleStatusPending || origin != RuleOriginAuto || ttl != 7*24*3600 || !exp.Equal(at.Add(defenseProposalTTL)) {
		t.Fatalf("L5 应是待确认的提议：%s %s %d %v", status, origin, ttl, exp)
	}
	b, _ := currentBundle(t, svc, ctx)
	for _, r := range b.Rules {
		if r.Level == 5 {
			t.Fatalf("待确认的提议不能下发：%+v", r)
		}
	}
	// 人确认之后才进规则包
	var id int64
	if err := e.row(ctx, `SELECT id FROM node_defense_rules WHERE level = 5`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDefenseRule(ctx, id, 0, "画像证据充分，确认长期封禁"); err != nil {
		t.Fatal(err)
	}
	b, _ = currentBundle(t, svc, ctx)
	var l4, l5 *defrules.Rule
	for i, r := range b.Rules {
		if r.Prefix == netip.MustParsePrefix("203.0.113.77/32") {
			if r.Level == 4 {
				l4 = &b.Rules[i]
			} else {
				l5 = &b.Rules[i]
			}
		}
	}
	if l4 == nil || l5 == nil || l5.TTL != 7*24*time.Hour {
		t.Fatalf("同一前缀的 L4 与 L5 应同时下发：%+v", b.Rules)
	}
}

// 共享出口类网络不自动处置；机房类照常；与豁免重叠的不建；认证成功过的来源不在候选里。
func TestDecideSkipsSharedExitsExemptAndAuthenticatedPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	now := svc.now()
	tb := "1.0.16.0\t1.0.16.255\t4134\tCN\tCHINANET-BACKBONE\n" + // 固网运营商：共享出口
		"1.0.32.0\t1.0.32.255\t37963\tCN\tALIBABA-CN-NET\n" + // 国内机房
		"1.0.48.0\t1.0.48.255\t37963\tCN\tALIBABA-CN-NET\n"
	loadTable(t, svc, tb, "sha-d")
	seedScan(t, e, ctx, now, srv, "1.0.16.5", 100)    // 运营商
	seedScan(t, e, ctx, now, srv, "1.0.32.5", 100)    // 机房，会被封
	seedScan(t, e, ctx, now, srv, "1.0.48.5", 100)    // 机房但被豁免
	seedScan(t, e, ctx, now, srv, "203.0.113.5", 100) // 认证成功过
	e.mustExec(t, ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level, authenticated)
		VALUES (date_trunc('hour', ?::timestamptz), ?, '203.0.113.5', 6, 1, 0, true)
		ON CONFLICT (hour_start, server_id, source, scenario, inbound, detail) DO UPDATE SET authenticated = true`, now, srv)
	if _, err := svc.CreateExemption(ctx, DefenseExemptionInput{Prefix: "1.0.48.0/24", Note: "自家"}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.DecideDefense(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Blocked != 1 || res.Shared != 1 || res.Exempt != 1 {
		t.Fatalf("%+v", res)
	}
	var p string
	if err := e.row(ctx, `SELECT prefix::text FROM node_defense_rules WHERE origin = 'auto'`).Scan(&p); err != nil || p != "1.0.32.5/32" {
		t.Fatalf("只该封那个机房来源：%q %v", p, err)
	}
}

func TestDecideRespectsSwitchesPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	seedScan(t, e, ctx, svc.now(), srv, "203.0.113.77", 100)
	for name, in := range map[string]DefenseSettingsInput{
		"L4 off":  {Mode: "enforce", Level2: "enforce", Level3: "monitor", Level4: "off", Level5: "monitor", Note: "测开关"},
		"总开关 off": {Mode: "off", Level2: "enforce", Level3: "monitor", Level4: "monitor", Level5: "monitor", Note: "测开关"},
	} {
		if _, err := svc.UpdateDefenseSettings(ctx, in); err != nil {
			t.Fatal(err)
		}
		res, err := svc.DecideDefense(ctx)
		if err != nil || !res.Skipped || res.Blocked != 0 {
			t.Fatalf("%s：应整个跳过：%+v %v", name, res, err)
		}
		if n := autoRuleCount(t, e, ctx, `true`); n != 0 {
			t.Fatalf("%s：不该建规则：%d", name, n)
		}
	}
}

// 一轮最多新建 50 条；在途总数到上限后不再建。
func TestDecideCapsPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	e.mustExec(t, ctx, `
		INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
		SELECT date_trunc('hour', ?::timestamptz) - (h || ' hours')::interval, ?, ('203.0.' || (10 + i / 200) || '.' || (i % 200 + 1))::inet, sc, 100, 2
		  FROM generate_series(0, 59) i, generate_series(0, 2) h, unnest(ARRAY[1, 6, 8, 9]) sc`, svc.now(), srv)
	res, err := svc.DecideDefense(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Candidates != 60 || res.Blocked != decideMaxNew || res.Capped != 10 {
		t.Fatalf("%+v", res)
	}
	if n := autoRuleCount(t, e, ctx, `status = 'active'`); n != decideMaxNew {
		t.Fatalf("应建 %d 条：%d", decideMaxNew, n)
	}

	// 总量上限：在途规则已满时一条也不建
	e.mustExec(t, ctx, `
		INSERT INTO node_defense_rules (prefix, level, reason, origin, status, ttl_seconds, created_at, expires_at, activated_at)
		SELECT ('100.64.' || (i / 250) || '.' || (i % 250 + 1) || '/32')::cidr, 4, 1, 'manual', 'active', 3600, ?::timestamptz,
		       ?::timestamptz + interval '1 hour', ?::timestamptz FROM generate_series(0, ?) AS i`, svc.now(), svc.now(), svc.now(), DefenseRuleMax-decideMaxNew-1)
	res, err = svc.DecideDefense(ctx)
	if err != nil || res.Blocked != 0 || res.Capped != 60 {
		t.Fatalf("总量满了不该再建：%+v %v", res, err)
	}
}

// trustChecker 是共用出口端口的假实现：按来源给出近 days 天在线用过它的订阅，记下被问的天数。
type trustChecker struct {
	holders map[string][]uuid.UUID
	days    int
	err     error
}

func (c *trustChecker) SharedSourceHolders(_ context.Context, ips []string, days int) (map[string][]uuid.UUID, error) {
	c.days = days
	if c.err != nil {
		return nil, c.err
	}
	out := map[string][]uuid.UUID{}
	for _, ip := range ips {
		if subs, ok := c.holders[ip]; ok {
			out[ip] = subs
		}
	}
	return out, nil
}

// 中转出口误封（PR #250）：近 7 天有用户经它在线（在线历史有记录，防御小时表里不必有认证标记）的来源，画像再 severe 也不自动封；
// IPv6 按 /64 问；没有在线记录的照封。
func TestDecideSparesSourcesOnlineWithin7DaysPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	now := svc.now()
	for _, src := range []string{"203.0.113.20", "203.0.113.22", "2001:db8:1::/64"} {
		seedScan(t, e, ctx, now, srv, src, 100)
	}
	chk := &trustChecker{holders: map[string][]uuid.UUID{"203.0.113.20": {uuid.New()}, "2001:db8:1::": {uuid.New()}}}
	svc.UseSharedExitChecker(chk)

	// 查不到在线记录时整轮不封：宁可这一轮不动，也不在不知道是不是真用户的情况下封
	chk.err = context.DeadlineExceeded
	if _, err := svc.DecideDefense(ctx); err == nil {
		t.Fatal("在线记录查询失败应让这一轮报错")
	}
	if n := autoRuleCount(t, e, ctx, `true`); n != 0 {
		t.Fatalf("查询失败时不该建规则：%d", n)
	}
	chk.err = nil

	res, err := svc.DecideDefense(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if chk.days != 7 {
		t.Fatalf("应查近 7 天的在线记录，查的是 %d 天", chk.days)
	}
	var got string
	if err := e.row(ctx, `SELECT string_agg(prefix::text, ',' ORDER BY prefix) FROM node_defense_rules WHERE origin = 'auto'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "203.0.113.22/32" {
		t.Fatalf("只该封没有在线记录的来源，得 %v（%+v）", got, res)
	}
	if res.Blocked != 1 || res.Trusted != 2 {
		t.Fatalf("%+v", res)
	}
}

// 近 7 天在线过的来源不自动封 L4，但已经被封过 3 次以上又判为 severe 的，L5 提议照出，等人看了再定。
func TestDecideTrustedRepeatOffenderStillProposedPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	at := svc.now()
	for i, adv := range []time.Duration{0, 11 * time.Minute, 61 * time.Minute} {
		at = at.Add(adv)
		clockAt(svc, at)
		seedScan(t, e, ctx, at, srv, "203.0.113.30", 100)
		if res, err := svc.DecideDefense(ctx); err != nil || res.Blocked != 1 {
			t.Fatalf("第 %d 次：%+v %v", i+1, res, err)
		}
	}
	svc.UseSharedExitChecker(&trustChecker{holders: map[string][]uuid.UUID{"203.0.113.30": {uuid.New()}}})
	at = at.Add(24*time.Hour + time.Minute)
	clockAt(svc, at)
	seedScan(t, e, ctx, at, srv, "203.0.113.30", 100)
	res, err := svc.DecideDefense(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Blocked != 0 || res.Trusted != 1 || res.Proposed != 1 {
		t.Fatalf("%+v", res)
	}
	if n := autoRuleCount(t, e, ctx, `level = 4 AND status = 'active'`); n != 0 {
		t.Fatalf("在线过的来源不该再有生效的 L4：%d", n)
	}
	var status string
	var strikes int
	if err := e.row(ctx, `SELECT status, strikes FROM node_defense_rules WHERE level = 5`).Scan(&status, &strikes); err != nil ||
		status != RuleStatusPending || strikes != 3 {
		t.Fatalf("L5 应是待确认的提议、封禁次数记已有的 3 次：%s %d %v", status, strikes, err)
	}
	res, err = svc.DecideDefense(ctx)
	if err != nil || res.Proposed != 0 || res.Existing != 1 {
		t.Fatalf("已有提议不重复：%+v %v", res, err)
	}
}

// 在途规则只差 1 条到上限时，重犯够数的来源要同时建 L4 与 L5 提议，放不下就整个不建，不能冲过 DefenseRuleMax。
func TestDecideRespectsRuleMaxWithProposalPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	now := svc.now()
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, note, evidence, strikes, ttl_seconds, created_at, expires_at, activated_at)
		VALUES ('203.0.113.40/32', 4, 4, 'auto', 'expired', '', '[]', 3, 86400, ?::timestamptz - interval '2 days', ?::timestamptz - interval '1 day', ?::timestamptz - interval '2 days')`, now, now, now)
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, note, evidence, strikes, ttl_seconds, created_at, expires_at, activated_at)
		SELECT ('10.' || (i / 250) || '.' || (i % 250) || '.0/24')::cidr, 4, 1, 'manual', 'active', '', '[]', 1, 3600, ?::timestamptz, ?::timestamptz + interval '1 hour', ?::timestamptz
		  FROM generate_series(1, ?) i`, now, now, now, DefenseRuleMax-1)
	seedScan(t, e, ctx, now, srv, "203.0.113.40", 100)
	res, err := svc.DecideDefense(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Blocked != 0 || res.Proposed != 0 || res.Capped != 1 {
		t.Fatalf("放不下 L4 加 L5 应整个跳过：%+v", res)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_rules WHERE status IN ('pending', 'active')`); n != DefenseRuleMax-1 {
		t.Fatalf("在途规则不该超过上限：%d", n)
	}
}

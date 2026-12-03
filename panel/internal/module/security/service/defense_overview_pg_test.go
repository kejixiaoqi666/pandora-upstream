package service

// 防御总览的 B 批口径（defense_overview.go、defense_attention.go）：来源按角色分三栏、排行只看陌生来源并按风险分排、
// 生效规则带出、按入站小表、结论层计数。

import (
	"net/netip"
	"testing"
	"time"
)

func TestDefenseOverviewRolesRankingAndInboundsPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	server := seedTrafficServer(t, ctx, e)
	node := seedTrafficNode(t, ctx, e, &server, "1")
	var nodeName string
	if err := e.row(ctx, `SELECT name FROM nodes WHERE id = ?`, node).Scan(&nodeName); err != nil {
		t.Fatal(err)
	}
	n1 := node.String()
	now := svc.now()
	mk := func(src string, scen int, count uint32, inbound string) DefenseBucket {
		return DefenseBucket{Source: netip.MustParseAddr(src), Scenario: scen, Count: count, Inbound: inbound,
			FirstAt: now.Add(-50 * time.Second), LastAt: now.Add(-10 * time.Second), Level: 1}
	}
	infra := mk("192.0.2.0", 6, 1000, n1) // 中转入口折成的一桶：背后是别人的客户端
	infra.Infrastructure = true
	auth := mk("198.51.100.9", 6, 3, n1) // 认证成功过：多半是真用户
	auth.Authenticated = true
	r := DefenseReport{BootID: "b1", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Stats: DefenseStats{Mode: "enforce", AppliedSettingsRevision: 1 << 40, RulesActive: 1},
		Buckets: []DefenseBucket{
			infra, auth,
			mk("203.0.113.50", 5, 100, "n2"), // 陌生：事件多但只是协议乱码，分低
			mk("203.0.113.60", 11, 3, n1),    // 陌生：内核判定端口扫描，severe，已被规则封着
			mk("203.0.113.60", 11, 2, "n2"),
			mk("203.0.113.90", 11, 1, "n2"), // 陌生：同样 severe，但还没有规则
		}}
	if err := svc.IngestDefense(ctx, server, r); err != nil {
		t.Fatal(err)
	}
	// 自动建的生效 L4 封着 .60；人工建的生效 L4 封着 .91（没有事件）；自动提议的 L5 等确认；3 天前就撤销的旧规则不计。
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, ttl_seconds, created_at, expires_at, activated_at)
		VALUES ('203.0.113.60/32', 4, 2, 'auto', 'active', 3600, ?, ?, ?)`, now.Add(-time.Hour), now.Add(time.Hour), now.Add(-time.Hour))
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, ttl_seconds, created_at, expires_at, activated_at)
		VALUES ('203.0.113.91/32', 4, 1, 'manual', 'active', 3600, ?, ?, ?)`, now.Add(-30*time.Minute), now.Add(30*time.Minute), now.Add(-30*time.Minute))
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, ttl_seconds, created_at, expires_at)
		VALUES ('203.0.113.70/32', 5, 4, 'auto', 'pending', 86400, ?, ?)`, now.Add(-2*time.Hour), now.AddDate(0, 0, 7))
	// 8 天前的提议没人确认、已过提议有效期（作废任务还没跑到）：不算待确认。
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, ttl_seconds, created_at, expires_at)
		VALUES ('203.0.113.71/32', 5, 4, 'auto', 'pending', 86400, ?, ?)`, now.AddDate(0, 0, -8), now.AddDate(0, 0, -1))
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, ttl_seconds, created_at, expires_at, activated_at, revoked_at)
		VALUES ('203.0.113.80/32', 4, 1, 'manual', 'revoked', 3600, ?, ?, ?, ?)`, now.AddDate(0, 0, -3), now.AddDate(0, 0, -3).Add(time.Hour), now.AddDate(0, 0, -3), now.AddDate(0, 0, -3))

	v, err := svc.DefenseOverview(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	tot := v.Totals
	if tot.Events != 1109 || tot.Sources != 5 ||
		tot.InfrastructureEvents != 1000 || tot.InfrastructureSources != 1 ||
		tot.AuthenticatedEvents != 3 || tot.AuthenticatedSources != 1 ||
		tot.StrangerEvents != 106 || tot.StrangerSources != 3 {
		t.Fatalf("三栏合计不对：%+v", tot)
	}
	if len(v.Sources) != 3 {
		t.Fatalf("排行只该有三个陌生来源：%+v", v.Sources)
	}
	if v.Sources[0].Source != "203.0.113.60" || v.Sources[1].Source != "203.0.113.90" || v.Sources[2].Source != "203.0.113.50" {
		t.Fatalf("应按风险分排（同分按事件数），不是只按事件数：%s %s %s", v.Sources[0].Source, v.Sources[1].Source, v.Sources[2].Source)
	}
	if v.Sources[0].Risk == nil || v.Sources[2].Risk == nil || v.Sources[0].Risk.Score <= v.Sources[2].Risk.Score {
		t.Fatalf("风险分应前高后低：%+v %+v", v.Sources[0].Risk, v.Sources[2].Risk)
	}
	if v.Sources[0].Risk.Features.Inbounds != 2 {
		t.Fatalf("入站数从小时汇总数：%d", v.Sources[0].Risk.Features.Inbounds)
	}
	if rl := v.Sources[0].Rule; rl == nil || rl.Level != 4 || !rl.ExpiresAt.Equal(now.Add(time.Hour).Truncate(time.Microsecond)) {
		t.Fatalf("生效规则要带出：%+v", rl)
	}
	if v.Sources[1].Rule != nil || v.Sources[2].Rule != nil {
		t.Fatalf("没被封的来源 rule 应为 nil：%+v %+v", v.Sources[1].Rule, v.Sources[2].Rule)
	}

	if len(v.Inbounds) != 2 {
		t.Fatalf("按入站应有两行：%+v", v.Inbounds)
	}
	a, b := v.Inbounds[0], v.Inbounds[1]
	if a.Inbound != n1 || a.NodeName != nodeName || a.Events != 1006 || a.Sources != 3 || a.Strangers != 1 || a.Servers != 1 || a.TopScenario != "auth_fail" {
		t.Fatalf("入站 n1：%+v", a)
	}
	if b.Inbound != "n2" || b.NodeName != "" || b.Events != 103 || b.Sources != 3 || b.Strangers != 3 || b.TopScenario != "protocol_garbage" {
		t.Fatalf("入站 n2（不是节点 id，名字为空）：%+v", b)
	}

	at := v.Attention
	if at.PendingL5 != 1 || at.ActiveRules != 2 || at.AutoRules24h != 2 || at.HighRiskOpen != 1 {
		t.Fatalf("计数：待确认 %d、生效 %d、24 小时自动 %d、未处置高风险 %d", at.PendingL5, at.ActiveRules, at.AutoRules24h, at.HighRiskOpen)
	}
	if len(at.Servers) != 1 || at.Servers[0].Code != VerdictOK || at.Servers[0].ServerID != server {
		t.Fatalf("节点结论：%+v", at.Servers)
	}
	keys := map[string]bool{}
	for _, it := range at.Items {
		keys[it.Key] = true
	}
	if !keys["pending_l5"] || !keys["auto_rules"] || !keys["high_risk"] || len(at.Items) != 3 {
		t.Fatalf("事项不对：%+v", at.Items)
	}
	// 外部 IP 情报下载关着：总览带上「已暂停」，页面不把没更新当成过期；开着、没接开关读取端都按没暂停。
	if v.IntelFetchPaused {
		t.Fatal("没接开关读取端时应按没暂停")
	}
	for _, on := range []bool{false, true} {
		svc.UseSwitches(&fakeSwitches{on: on})
		if v, err := svc.DefenseOverview(ctx, 24); err != nil || v.IntelFetchPaused != !on {
			t.Fatalf("开关=%v：IntelFetchPaused=%v %v", on, v.IntelFetchPaused, err)
		}
	}
}

package service

// 内核层端口扫描信号（syn_scan）进决策引擎：一次标记就够建 L4，不被「至少 20 条事件」的门槛挡住；认证过的来源与其他场景不受影响。

import (
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/defprofile"
)

func TestSynScanTriggersL4WithoutEventThresholdPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	now := svc.now()
	// 只有一条 syn_scan 事件：以前会因为事件数不到 20 被跳过
	e.mustExec(t, ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
		VALUES (date_trunc('hour', ?::timestamptz), ?, '203.0.113.90', 11, 1, 2)`, now, srv)
	// 同样一条事件但场景是 tls_garbage：仍然不做画像
	e.mustExec(t, ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
		VALUES (date_trunc('hour', ?::timestamptz), ?, '203.0.113.91', 2, 1, 2)`, now, srv)
	// 内核标记了，但这个来源在节点上认证成功过：总览里就不列，不处置
	e.mustExec(t, ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level, authenticated)
		VALUES (date_trunc('hour', ?::timestamptz), ?, '203.0.113.92', 11, 1, 2, true)`, now, srv)

	if p := svc.ProfileSources(ctx, []string{"203.0.113.90"})["203.0.113.90"]; p.Band != defprofile.BandSevere {
		t.Fatalf("单次 syn_scan 应是 severe：%+v", p)
	}
	res, err := svc.DecideDefense(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Candidates != 1 || res.Blocked != 1 {
		t.Fatalf("只有 203.0.113.90 该被处置：%+v", res)
	}
	var prefix, evidence string
	var level, ttl int
	if err := e.row(ctx, `SELECT prefix::text, evidence::text, level, ttl_seconds FROM node_defense_rules`).Scan(&prefix, &evidence, &level, &ttl); err != nil {
		t.Fatal(err)
	}
	if prefix != "203.0.113.90/32" || level != 4 || ttl != 600 || !strings.Contains(evidence, `"code": "syn_scan"`) {
		t.Fatalf("规则不对：%s level=%d ttl=%d\n%s", prefix, level, ttl, evidence)
	}
	if n := autoRuleCount(t, e, ctx, `true`); n != 1 {
		t.Fatalf("应只有一条自动规则：%d", n)
	}
}

func TestHasScenario(t *testing.T) {
	cases := []struct {
		list string
		n    int
		want bool
	}{
		{"", 11, false},
		{"11", 11, true},
		{"1,9,11", 11, true},
		{"1, 11 ,9", 11, true},
		{"1,111", 11, false},
		{"110,1", 11, false},
		{"1,x,11", 11, true},
		{"1,2", 11, false},
	}
	for _, c := range cases {
		if got := hasScenario(c.list, c.n); got != c.want {
			t.Errorf("hasScenario(%q,%d)=%v", c.list, c.n, got)
		}
	}
}

package service

// 永久 L5（PR #254 重做）的 PostgreSQL 集成测试：面板上不到期、节点包里仍最长 30 天、签发去重不被永久规则打破、
// 在途规则再多也列得出来撤得掉。

import (
	"testing"
	"time"

	"github.com/aegispanel/nodeapi/defrules"
)

// 永久 L5：库里记 9999-12-31，节点包里按最长 30 天下发；过了 400 天仍生效、重签仍续满；L4 不能永久。
func TestCreatePermanentL5RulePG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	if f := exFields(t, errOf(svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, Permanent: true}))); f["ttl"] == "" {
		t.Fatalf("L4 不能永久：%v", f)
	}
	r, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.0/24", Level: 5, Permanent: true, Note: "永久"})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Permanent || !r.ExpiresAt.Equal(DefensePermanentExpiry) || r.TTL != DefenseLongMaxTTL || r.Status != RuleStatusActive {
		t.Fatalf("永久规则结果不对：%+v", r)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_rules WHERE permanent AND level = 5 AND expires_at = '9999-12-31T00:00:00Z'`); n != 1 {
		t.Fatalf("库里应记 permanent 与 9999-12-31：%d", n)
	}
	if b, _ := currentBundle(t, svc, ctx); len(b.Rules) != 1 || b.Rules[0].TTL != defrules.MaxTTL {
		t.Fatalf("节点包里应按最长 30 天下发：%+v", b.Rules)
	}
	clockAt(svc, svc.now().Add(400*24*time.Hour))
	if _, err := svc.PublishDefenseRules(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_rules WHERE status = 'active'`); n != 1 {
		t.Fatalf("永久规则不该过期：%d", n)
	}
	if b, _ := currentBundle(t, svc, ctx); len(b.Rules) != 1 || b.Rules[0].TTL != defrules.MaxTTL {
		t.Fatalf("重签后仍应是 30 天：%+v", b.Rules)
	}
	r2, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "198.51.100.0/24", Level: 5, TTL: 2 * time.Hour})
	if err != nil || r2.Permanent || !r2.ExpiresAt.Equal(svc.now().Truncate(time.Microsecond).Add(2*time.Hour)) {
		t.Fatalf("普通 L5 不该是永久：%+v %v", r2, err)
	}
}

// 有永久规则时签发去重照常：内容没变就 6 小时才重签一次，不是每分钟都推进序号、整包重发。
func TestPermanentRuleKeepsReissueIntervalPG(t *testing.T) {
	svc, _, ctx, _ := newRulesEnv(t)
	t0 := svc.now()
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.0/24", Level: 5, Permanent: true}); err != nil {
		t.Fatal(err)
	}
	_, info := currentBundle(t, svc, ctx)
	for _, step := range []struct {
		after   time.Duration
		changed bool
	}{{time.Minute, false}, {5*time.Hour + 59*time.Minute, false}, {6*time.Hour + time.Minute, true}} {
		clockAt(svc, t0.Add(step.after))
		res, err := svc.PublishDefenseRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if res.Changed != step.changed {
			t.Fatalf("过了 %v：重签=%v，应为 %v（序号 %d，上一包 %d）", step.after, res.Changed, step.changed, res.Seq, info.Seq)
		}
	}
	if _, after := currentBundle(t, svc, ctx); after.Seq != info.Seq+1 {
		t.Fatalf("6 小时里只该多签一次：%d → %d", info.Seq, after.Seq)
	}
}

// 在途规则超过列表的历史条数上限时，最早建的永久规则仍在规则列表里、能撤销；历史部分照旧限量。
func TestListShowsAllLiveRulesPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	perm, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.0/24", Level: 5, Permanent: true})
	if err != nil {
		t.Fatal(err)
	}
	now := svc.now()
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, note, evidence, strikes, ttl_seconds, created_at, expires_at, activated_at)
		SELECT ('10.' || (i / 250) || '.' || (i % 250) || '.0/24')::cidr, 4, 1, 'manual', 'active', '', '[]', 1, 3600,
		       ?::timestamptz + make_interval(secs => i), ?::timestamptz + interval '1 hour', ?::timestamptz
		  FROM generate_series(1, 600) i`, now, now, now)
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, note, evidence, strikes, ttl_seconds, created_at, expires_at, activated_at, revoked_at)
		SELECT ('11.' || (i / 250) || '.' || (i % 250) || '.0/24')::cidr, 4, 1, 'manual', 'revoked', '', '[]', 1, 3600,
		       ?::timestamptz - interval '1 day', ?::timestamptz + interval '1 hour', ?::timestamptz - interval '1 day', ?::timestamptz - interval '1 hour'
		  FROM generate_series(1, 600) i`, now, now, now, now)
	list, err := svc.ListDefenseRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	live, history, found := 0, 0, false
	for _, r := range list {
		if r.Status == RuleStatusActive {
			live++
		} else {
			history++
		}
		found = found || (r.ID == perm.ID && r.Permanent)
	}
	if live != 601 || history != defenseRuleHistoryLimit || !found {
		t.Fatalf("在途应全列 601 条、历史限 %d 条、永久规则在列：在途 %d 历史 %d 找到 %v", defenseRuleHistoryLimit, live, history, found)
	}
	if err := svc.RevokeDefenseRule(ctx, perm.ID, "误封"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_rules WHERE permanent AND status = 'active'`); n != 0 {
		t.Fatalf("永久规则应已撤销：%d", n)
	}
}

package service

import (
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

func auditData(t *testing.T, e *pgEnv, action string, kind ...string) string {
	t.Helper()
	k := ""
	if len(kind) > 0 {
		k = kind[0]
	}
	var data string
	err := testkit.DB(t).Conn(e.ctx).Raw("SELECT data::text FROM audit_events WHERE action = ? AND (? = '' OR data->>'kind' = ?) ORDER BY occurred_at DESC LIMIT 1", action, k, k).Scan(&data).Error
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func addIn(action, reason string, values ...string) AddRulesInput {
	return AddRulesInput{Kind: KindIP, Action: action, Scope: ScopeAll, Reason: reason, Values: values}
}

// 名单写入防自锁：过宽的网段、包含自己来源地址的拦截规则一律拒绝，且不写库。
func TestAddRulesRefusesWideAndSelfCoveringRules(t *testing.T) {
	e := newPGEnv(t) // 请求来源是 203.0.113.42
	for _, v := range []string{"0.0.0.0/0", "10.0.0.0/8", "::/0", "2001:db8::/16"} {
		for _, action := range []string{ActionDeny, ActionAllow} {
			if _, err := e.svc.AddRules(e.ctx, addIn(action, "测试", v)); !isCode(err, errs.ValidationFailed) {
				t.Fatalf("%s %s 应被拒（太宽）：%v", action, v, err)
			}
		}
	}
	for _, v := range []string{"203.0.113.42", "203.0.113.0/24", "203.0.0.0/16"} {
		if _, err := e.svc.AddRules(e.ctx, addIn(ActionDeny, "测试", v)); !isCode(err, errs.ValidationFailed) {
			t.Fatalf("拦截 %s 包含自己的来源地址，应被拒：%v", v, err)
		}
	}
	// 放行自己没问题；别人的网段、/16 与 /32 的边界可以加
	for _, c := range []struct{ action, v string }{
		{ActionAllow, "203.0.113.42"}, {ActionDeny, "198.51.100.0/24"}, {ActionDeny, "192.0.0.0/16"}, {ActionDeny, "2001:db8::/32"},
	} {
		if _, err := e.svc.AddRules(e.ctx, addIn(c.action, "测试", c.v)); err != nil {
			t.Fatalf("%s %s 应能加：%v", c.action, c.v, err)
		}
	}
	// 一批里有一条不合规，整批不写
	before := auditData(t, e, ActionRuleAdd)
	if _, err := e.svc.AddRules(e.ctx, addIn(ActionDeny, "测试", "198.51.101.0/24", "0.0.0.0/0")); err == nil {
		t.Fatal("带宽网段的整批应被拒")
	}
	if auditData(t, e, ActionRuleAdd) != before {
		t.Fatal("被拒的整批不该写审计")
	}
	ls, _, err := e.svc.ListRules(e.ctx, RuleFilter{Q: "198.51.101.0", Limit: 10})
	if err != nil || len(ls) != 0 {
		t.Fatalf("被拒的整批里合规的那条也不该落库：%v %v", ls, err)
	}
}

// 写名单、删名单、保存设置的原因选填（11-10 起）、超长拒绝；审计里记具体值（令牌只记哈希前 12 位）和原因。
func TestRuleAndSettingsWritesReasonAndAuditValues(t *testing.T) {
	e := newPGEnv(t)
	if _, err := e.svc.AddRules(e.ctx, addIn(ActionDeny, strings.Repeat("字", 201), "198.51.100.7")); !isCode(err, errs.ValidationFailed) {
		t.Fatalf("加名单原因超长应被拒：%v", err)
	}
	if _, err := e.svc.AddRules(e.ctx, addIn(ActionDeny, "扫描器来源", "198.51.100.7")); err != nil {
		t.Fatal(err)
	}
	d := auditData(t, e, ActionRuleAdd, KindIP)
	if !strings.Contains(d, "198.51.100.7") || !strings.Contains(d, "扫描器来源") {
		t.Fatalf("加名单审计应带值与原因：%s", d)
	}
	// 不写原因也能加（同一事务里 occurred_at 相同，放在上面的审计断言之后，免得被它取到）
	if _, err := e.svc.AddRules(e.ctx, addIn(ActionDeny, "   ", "198.51.100.8")); err != nil {
		t.Fatalf("加名单不写原因应放行：%v", err)
	}
	tok := "leaked-token-value-0001"
	if _, err := e.svc.AddRules(e.ctx, AddRulesInput{Kind: KindToken, Action: ActionDeny, Scope: ScopeSubscription, Reason: "泄露", Values: []string{tok}}); err != nil {
		t.Fatal(err)
	}
	d = auditData(t, e, ActionRuleAdd, KindToken)
	if strings.Contains(d, tok) || !strings.Contains(d, TokenHash(tok)[:12]) || strings.Contains(d, TokenHash(tok)[:13]) {
		t.Fatalf("令牌只能记哈希前 12 位：%s", d)
	}

	ls, _, err := e.svc.ListRules(e.ctx, RuleFilter{Q: "198.51.100.7", Limit: 10})
	if err != nil || len(ls) != 1 {
		t.Fatalf("应有 1 条：%v %v", ls, err)
	}
	if err := e.svc.DeleteRule(e.ctx, ls[0].ID, strings.Repeat("字", 201)); !isCode(err, errs.ValidationFailed) {
		t.Fatalf("删名单原因超长应被拒：%v", err)
	}
	if err := e.svc.DeleteRule(e.ctx, ls[0].ID, "误加"); err != nil {
		t.Fatal(err)
	}
	d = auditData(t, e, ActionRuleDelete)
	if !strings.Contains(d, "198.51.100.7") || !strings.Contains(d, "误加") {
		t.Fatalf("删名单审计应留下被删的值与原因：%s", d)
	}

	in, err := e.svc.GetSettings(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	in.SubIPPerMinute = 77
	if _, err := e.svc.SaveSettings(e.ctx, in, strings.Repeat("字", 201)); !isCode(err, errs.ValidationFailed) {
		t.Fatalf("保存设置原因超长应被拒：%v", err)
	}
	if got, _ := e.svc.GetSettings(e.ctx); got.SubIPPerMinute == 77 {
		t.Fatal("被拒的保存不该落库")
	}
	if _, err := e.svc.SaveSettings(e.ctx, in, "压低订阅限流"); err != nil {
		t.Fatal(err)
	}
	if d := auditData(t, e, ActionSettingsSave); !strings.Contains(d, "压低订阅限流") {
		t.Fatalf("设置审计应带原因：%s", d)
	}
}

// guard-reset 的服务端部分：拦截模式回到监控，其余设置不动；已经是监控就什么都不做。
func TestResetToMonitor(t *testing.T) {
	e := newPGEnv(t)
	in, _ := e.svc.GetSettings(e.ctx)
	in.Mode, in.SubIPPerMinute = ModeEnforce, 55
	if _, err := e.svc.SaveSettings(e.ctx, in, "开拦截"); err != nil {
		t.Fatal(err)
	}
	changed, err := e.svc.ResetToMonitor(e.ctx, "本机复位")
	if err != nil || !changed {
		t.Fatalf("应改成监控：%v %v", changed, err)
	}
	got, _ := e.svc.GetSettings(e.ctx)
	if got.Mode != ModeMonitor || got.SubIPPerMinute != 55 {
		t.Fatalf("只改模式、其余不动：%+v", got)
	}
	if e.svc.snap.Load().mode != ModeMonitor {
		t.Fatal("快照应立即回到监控")
	}
	if changed, err := e.svc.ResetToMonitor(e.ctx, "本机复位"); err != nil || changed {
		t.Fatalf("已是监控应不动：%v %v", changed, err)
	}
}

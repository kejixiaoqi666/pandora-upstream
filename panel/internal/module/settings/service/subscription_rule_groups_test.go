package service

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestRuleGroupsDefaultsEmptyStore(t *testing.T) {
	s := newService(&kvStore{kv: map[string]json.RawMessage{}}, fakeTx{}, nil, nil, &auditLog{})
	gs, err := s.SubscriptionRuleGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 2 || gs[0].Preset != RuleGroupPresetClaude || gs[1].Preset != RuleGroupPresetAntigravity {
		t.Fatalf("缺省应是两组预置：%+v", gs)
	}
	for _, g := range gs {
		if g.Enabled || !slices.Equal(g.ExcludeCountries, []string{"HK"}) || len(g.Rules) == 0 {
			t.Fatalf("预置组缺省关、排除香港、有规则：%+v", g)
		}
	}
	// 缺省值本身要能通过校验，且规整后不变（不然后台原样保存一次就会写出不同的值）
	norm, err := normalizeRuleGroups(gs)
	if err != nil || ruleGroupsDigest(norm) != ruleGroupsDigest(gs) {
		t.Fatalf("缺省值规整后变了：%v", err)
	}
}

// 存过空列表（删光了）：读回空列表，不回落到缺省两组。
func TestRuleGroupsStoredEmptyStaysEmpty(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{keySubscriptionRuleGroups: json.RawMessage(`[]`)}}
	s := newService(st, fakeTx{}, nil, nil, &auditLog{})
	gs, err := s.SubscriptionRuleGroups(context.Background())
	if err != nil || gs == nil || len(gs) != 0 {
		t.Fatalf("got %+v %v", gs, err)
	}
}

func TestSetRuleGroupsNormalizesAuditsAndNotifies(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newService(st, fakeTx{}, nil, nil, al)
	ln := &countingListener{}
	s.UseSubscriptionExtrasListener(ln)
	ctx := context.Background()

	// 原样存回缺省值：没有行时与缺省相同算没变，不写行、不审计、不通知
	if err := s.SetSubscriptionRuleGroups(ctx, DefaultSubscriptionRuleGroups()); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.kv[keySubscriptionRuleGroups]; ok || len(al.entries) != 0 || ln.extras != 0 {
		t.Fatalf("没变不该写：行=%v 审计=%d 通知=%d", ok, len(al.entries), ln.extras)
	}

	gs := DefaultSubscriptionRuleGroups()
	gs[0].Enabled = true
	gs[0].Name = "  AI 助手 "
	gs[1].Rules = []string{" domain-suffix,Example.COM ", "", "IP-CIDR,198.51.100.7/24", "DOMAIN-SUFFIX,example.com", "ip-cidr6,2001:DB8::/32", "IP-ASN,64500"}
	gs[1].ExcludeCountries = []string{"jp", "HK", "JP"}
	gs = append(gs, SubscriptionRuleGroup{Name: "流媒体", Rules: []string{"DOMAIN,a.example"}})
	err := s.SetSubscriptionRuleGroups(ctx, gs)
	// 198.51.100.7/24 不是网段起点
	assertRuleGroupField(t, err, "rule_groups.1.rules", "IP-CIDR 的值不对：IP-CIDR,198.51.100.7/24")
	gs[1].Rules[2] = "IP-CIDR,198.51.100.0/24"
	err = s.SetSubscriptionRuleGroups(ctx, gs)
	// 「流媒体」是渲染器保留的组名
	assertRuleGroupField(t, err, "rule_groups.2.name", "「流媒体」是订阅里已有的组名或客户端内置策略，换一个")
	gs[2].Name = "视频"
	if err := s.SetSubscriptionRuleGroups(ctx, gs); err != nil {
		t.Fatal(err)
	}
	got, err := s.SubscriptionRuleGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Name != "AI 助手" || !got[0].Enabled {
		t.Fatalf("组名去空白、开关：%+v", got[0])
	}
	if want := []string{"DOMAIN-SUFFIX,example.com", "IP-CIDR,198.51.100.0/24", "IP-CIDR6,2001:db8::/32", "IP-ASN,64500"}; !slices.Equal(got[1].Rules, want) {
		t.Fatalf("规则规整：%v，要 %v", got[1].Rules, want)
	}
	if !slices.Equal(got[1].ExcludeCountries, []string{"JP", "HK"}) {
		t.Fatalf("国家规整：%v", got[1].ExcludeCountries)
	}
	if len(got) != 3 || got[2].Enabled || got[2].Preset != "" {
		t.Fatalf("新加的组：%+v", got)
	}
	if len(al.entries) != 1 || ln.extras != 1 {
		t.Fatalf("改了一次：审计 %d 通知 %d", len(al.entries), ln.extras)
	}
	ent := al.entries[0]
	if ent.action != auditSubscriptionExtrasChanged || ent.resourceType != auditResourceSettings || ent.data["group"] != "subscription" {
		t.Fatalf("审计：%s %s %v", ent.action, ent.resourceType, ent.data["group"])
	}
	before, _ := ent.data["before"].(map[string]any)
	after, _ := ent.data["after"].(map[string]any)
	if after[keySubscriptionRuleGroups+"_count"] != 3 || !slices.Equal(after[keySubscriptionRuleGroups+"_enabled"].([]string), []string{"AI 助手"}) ||
		after[keySubscriptionRuleGroups+"_sha256"] != ruleGroupsDigest(got) || before[keySubscriptionRuleGroups+"_stored"] != false {
		t.Fatalf("审计内容：before %v after %v", before, after)
	}
	// 审计里只有条数与摘要，不写整份规则
	raw, _ := json.Marshal(ent.data)
	if strings.Contains(string(raw), "example.com") || strings.Contains(string(raw), "anthropic") {
		t.Fatalf("审计里不该有整份规则：%s", raw)
	}

	// 再存同样的：不写、不审计、不通知
	if err := s.SetSubscriptionRuleGroups(ctx, got); err != nil {
		t.Fatal(err)
	}
	if len(al.entries) != 1 || ln.extras != 1 {
		t.Fatalf("没变不该再审计或通知：%d %d", len(al.entries), ln.extras)
	}
	// 删光：存成空列表
	if err := s.SetSubscriptionRuleGroups(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if string(st.kv[keySubscriptionRuleGroups]) != "[]" || len(al.entries) != 2 {
		t.Fatalf("删光应存 []：%s", st.kv[keySubscriptionRuleGroups])
	}
}

func TestSetRuleGroupsValidation(t *testing.T) {
	ctx := context.Background()
	s := newService(&kvStore{kv: map[string]json.RawMessage{}}, fakeTx{}, nil, nil, &auditLog{})
	g := func(name string, rules ...string) SubscriptionRuleGroup {
		return SubscriptionRuleGroup{Name: name, Rules: rules}
	}
	many := make([]SubscriptionRuleGroup, MaxSubscriptionRuleGroups+1)
	for i := range many {
		many[i] = g("组" + strings.Repeat("a", i+1))
	}
	tooManyRules := make([]string, MaxSubscriptionRuleGroupRules+1)
	for i := range tooManyRules {
		tooManyRules[i] = "DOMAIN,d" + strconv.Itoa(i) + ".example"
	}
	for _, tc := range []struct {
		name   string
		in     []SubscriptionRuleGroup
		field  string
		prefix string
	}{
		{"组太多", many, "rule_groups", "分流组最多 20 组"},
		{"组名空", []SubscriptionRuleGroup{g(" ")}, "rule_groups.0.name", "组名必填"},
		{"组名太长", []SubscriptionRuleGroup{g(strings.Repeat("长", 33))}, "rule_groups.0.name", "组名最多 32 个字"},
		{"组名控制字符", []SubscriptionRuleGroup{g("a\tb")}, "rule_groups.0.name", "组名不能包含换行或控制字符"},
		{"组名逗号", []SubscriptionRuleGroup{g("a,b")}, "rule_groups.0.name", "组名要以文字开头"},
		{"组名 YAML 词", []SubscriptionRuleGroup{g("No")}, "rule_groups.0.name", "组名要以文字开头"},
		{"组名 & 开头", []SubscriptionRuleGroup{g("& Google")}, "rule_groups.0.name", "组名要以文字开头"},
		{"组名保留（不分大小写）", []SubscriptionRuleGroup{g("global")}, "rule_groups.0.name", "「global」是订阅里已有的组名"},
		{"组名重复（不分大小写）", []SubscriptionRuleGroup{g("Video"), g("video")}, "rule_groups.1.name", "组名重复：video"},
		{"不认识的预置", []SubscriptionRuleGroup{{Preset: "openai", Name: "OpenAI"}}, "rule_groups.0.preset", "不认识的预置组"},
		{"预置重复", []SubscriptionRuleGroup{{Preset: RuleGroupPresetClaude, Name: "A"}, {Preset: RuleGroupPresetClaude, Name: "B"}}, "rule_groups.1.preset", "同一个预置组只能有一组"},
		{"规则类型", []SubscriptionRuleGroup{g("A", "PROCESS-NAME,chrome")}, "rule_groups.0.rules", "规则要写成「类型,值」"},
		{"规则没逗号", []SubscriptionRuleGroup{g("A", "example.com")}, "rule_groups.0.rules", "规则要写成「类型,值」"},
		{"规则控制字符", []SubscriptionRuleGroup{g("A", "DOMAIN,a\u0007.example")}, "rule_groups.0.rules", "规则太长或含控制字符"},
		{"规则太长", []SubscriptionRuleGroup{g("A", "DOMAIN,"+strings.Repeat("a", 300))}, "rule_groups.0.rules", "规则太长或含控制字符"},
		{"域名带逗号尾巴", []SubscriptionRuleGroup{g("A", "DOMAIN,a.example,DIRECT")}, "rule_groups.0.rules", "DOMAIN 的值不对"},
		{"IPv6 写进 IP-CIDR", []SubscriptionRuleGroup{g("A", "IP-CIDR,2001:db8::/32")}, "rule_groups.0.rules", "IP-CIDR 的值不对"},
		{"ASN 不是数字", []SubscriptionRuleGroup{g("A", "IP-ASN,AS13335")}, "rule_groups.0.rules", "IP-ASN 的值不对"},
		{"规则太多", []SubscriptionRuleGroup{g("A", tooManyRules...)}, "rule_groups.0.rules", "每组最多 500 条规则"},
		{"国家代码", []SubscriptionRuleGroup{{Name: "A", ExcludeCountries: []string{"HKG"}}}, "rule_groups.0.exclude_countries", "国家代码是两位字母"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.SetSubscriptionRuleGroups(ctx, tc.in)
			e := errs.As(err)
			if e == nil || e.Code != errs.ValidationFailed || !strings.HasPrefix(e.Fields[tc.field], tc.prefix) {
				t.Fatalf("要 %s 以 %q 开头，得到 %v", tc.field, tc.prefix, err)
			}
		})
	}
}

func assertRuleGroupField(t *testing.T, err error, field, want string) {
	t.Helper()
	e := errs.As(err)
	if e == nil || e.Code != errs.ValidationFailed || e.Fields[field] != want {
		t.Fatalf("要 %s = %q，得到 %v", field, want, err)
	}
}

// 组名里可以带 &（合并组名「Antigravity & Google」），存下来原样不变。
func TestSetRuleGroupsAmpersandName(t *testing.T) {
	ctx := context.Background()
	st := &kvStore{kv: map[string]json.RawMessage{}}
	s := newService(st, fakeTx{}, nil, nil, &auditLog{})
	in := []SubscriptionRuleGroup{{Preset: RuleGroupPresetAntigravity, Name: "Antigravity & Google", Enabled: true, Rules: []string{"DOMAIN-SUFFIX,google.com"}}}
	if err := s.SetSubscriptionRuleGroups(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := s.SubscriptionRuleGroups(ctx)
	if err != nil || len(got) != 1 || got[0].Name != "Antigravity & Google" {
		t.Fatalf("组名应原样存下：%+v %v", got, err)
	}
}

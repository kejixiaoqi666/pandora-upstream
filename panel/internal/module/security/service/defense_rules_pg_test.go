package service

// 显式规则、签名密钥、规则包编译与签发、策略预置（defense_rules.go / defense_sign.go / defense_compile.go）的 PostgreSQL 集成测试。

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/nodeapi/defrules"
)

func newRulesEnv(t *testing.T) (*Service, *trafficEnv, context.Context, uuid.UUID) {
	t.Helper()
	svc, e, ctx, admin := newDefenseSettingsEnv(t)
	sealer, err := crypto.NewSealer(bytes.Repeat([]byte{0x42}, 32), 1)
	if err != nil {
		t.Fatal(err)
	}
	svc.UseDefenseSealer(sealer)
	enableDefense(t, ctx, e)
	return svc, e, ctx, admin
}

// enableDefense 把节点防御的总开关打开（回滚事务里）。空库上迁移种下的缺省是 off（00209）：关着时自动判定整轮跳过，
// 测判定、规则、合并的用例都要先打开。
func enableDefense(t *testing.T, ctx context.Context, e *trafficEnv) {
	t.Helper()
	e.mustExec(t, ctx, `UPDATE node_defense_settings SET mode = 'enforce' WHERE id`)
}

func clockAt(svc *Service, at time.Time) { svc.now = func() time.Time { return at } }

// currentBundle 读当前规则包，验签并解码；任何一步失败都是测试失败。
func currentBundle(t *testing.T, svc *Service, ctx context.Context) (defrules.Bundle, DefenseBundleInfo) {
	t.Helper()
	info, ok, err := svc.CurrentDefenseBundle(ctx)
	if err != nil || !ok {
		t.Fatalf("应有规则包：ok=%v err=%v", ok, err)
	}
	if err := defrules.Verify(info.PublicKey, info.Bundle, info.Signature); err != nil {
		t.Fatalf("规则包签名不对：%v", err)
	}
	if info.KeyID != defrules.KeyID(info.PublicKey) {
		t.Fatalf("key_id 与公钥对不上：%s", info.KeyID)
	}
	b, err := defrules.Decode(info.Bundle)
	if err != nil {
		t.Fatalf("规则包解不开：%v", err)
	}
	if b.Kind != defrules.Snapshot || b.Seq != uint64(info.Seq) {
		t.Fatalf("应是序号 %d 的快照：%+v", info.Seq, b)
	}
	return b, info
}

func findRule(b defrules.Bundle, prefix string) (defrules.Rule, bool) {
	p := netip.MustParsePrefix(prefix)
	for _, r := range b.Rules {
		if r.Prefix == p {
			return r, true
		}
	}
	return defrules.Rule{}, false
}

func TestDefenseSigningKeyPG(t *testing.T) {
	svc, _, ctx, _ := newRulesEnv(t)
	a, err := svc.signer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.keyID != defrules.KeyID(a.pub) || len(a.pub) != 32 {
		t.Fatalf("key_id 应由公钥导出：%s", a.keyID)
	}
	if again, _ := svc.signer(ctx); again != a {
		t.Fatal("同一进程里应复用缓存")
	}
	// 另一个实例（重启 / 另一台面板）读到的是同一把
	other := cloneForTest(svc)
	other.UseDefenseSealer(svc.sealer)
	b, err := other.signer(ctx)
	if err != nil || b.keyID != a.keyID || !bytes.Equal(b.pub, a.pub) {
		t.Fatalf("应读到同一把密钥：%v %+v", err, b)
	}
	sig := b.sign([]byte("x"))
	if err := defrules.Verify(a.pub, []byte("x"), sig); err != nil {
		t.Fatalf("用另一个实例签的名应能用同一公钥验：%v", err)
	}
	// 没装配封存器：不可用，不生成明文私钥
	bare := cloneForTest(svc)
	if _, err := bare.signer(ctx); errs.As(err) == nil || errs.As(err).Code != errs.Unavailable {
		t.Fatalf("没有封存器应返回不可用：%v", err)
	}
	// 主密钥换了：打不开，不能静默重新生成（那会让所有节点拒收）
	wrong, _ := crypto.NewSealer(bytes.Repeat([]byte{0x24}, 32), 1)
	moved := cloneForTest(svc)
	moved.UseDefenseSealer(wrong)
	if _, err := moved.signer(ctx); err == nil || !strings.Contains(err.Error(), "主密钥") {
		t.Fatalf("主密钥不对应报错：%v", err)
	}
}

func TestCreateDefenseRuleValidationAndAuditPG(t *testing.T) {
	svc, e, ctx, admin := newRulesEnv(t)
	bad := []struct {
		name  string
		in    DefenseRuleInput
		field string
	}{
		{"空", DefenseRuleInput{Level: 4, TTL: time.Hour, Note: "测试"}, "prefix"},
		{"乱写", DefenseRuleInput{Prefix: "nope", Level: 4, TTL: time.Hour, Note: "测试"}, "prefix"},
		{"内网", DefenseRuleInput{Prefix: "10.1.2.3", Level: 4, TTL: time.Hour, Note: "测试"}, "prefix"},
		{"回环", DefenseRuleInput{Prefix: "127.0.0.1", Level: 4, TTL: time.Hour, Note: "测试"}, "prefix"},
		{"v4 太宽", DefenseRuleInput{Prefix: "203.0.0.0/15", Level: 4, TTL: time.Hour, Note: "测试"}, "prefix"},
		{"v6 太宽", DefenseRuleInput{Prefix: "2001:db8::/31", Level: 4, TTL: time.Hour, Note: "测试"}, "prefix"},
		{"级别", DefenseRuleInput{Prefix: "203.0.113.9", Level: 3, TTL: time.Hour, Note: "测试"}, "level"},
		{"L4 太长", DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: 25 * time.Hour, Note: "测试"}, "ttl"},
		{"L4 太短", DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: 30 * time.Second, Note: "测试"}, "ttl"},
		{"L5 太短", DefenseRuleInput{Prefix: "203.0.113.9", Level: 5, TTL: 30 * time.Minute, Note: "测试"}, "ttl"},
		{"L5 太长", DefenseRuleInput{Prefix: "203.0.113.9", Level: 5, TTL: 31 * 24 * time.Hour, Note: "测试"}, "ttl"},
		{"备注", DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: time.Hour, Note: strings.Repeat("字", 201)}, "note"},
	}
	for _, c := range bad {
		if f := exFields(t, errOf(svc.CreateDefenseRule(ctx, c.in))); f[c.field] == "" {
			t.Errorf("%s：应 422 并指向 %s：%v", c.name, c.field, f)
		}
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_rules`); n != 0 {
		t.Fatalf("失败的请求不该落库：%d", n)
	}

	ok := []struct{ in, want string }{
		{"203.0.113.9", "203.0.113.9/32"},
		{"2001:db8:5:6::1", "2001:db8:5:6::/64"},
		{"::ffff:198.51.100.7", "198.51.100.7/32"},
		{"203.0.114.77/24", "203.0.114.0/24"},
	}
	for _, c := range ok {
		r, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: c.in, Level: 4, TTL: 2 * time.Hour, Note: " 手工 "})
		if err != nil {
			t.Fatalf("%s：%v", c.in, err)
		}
		if r.Prefix.String() != c.want || r.Status != RuleStatusActive || r.Origin != RuleOriginManual || r.Note != "手工" ||
			r.Reason != RuleReasonManual || !r.ExpiresAt.Equal(svc.now().Add(2*time.Hour)) || r.ConfirmedBy == nil || *r.ConfirmedBy != admin {
			t.Fatalf("%s：结果不对 %+v", c.in, r)
		}
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND actor_id = ?`, ActionDefenseRuleCreate, admin); n != 4 {
		t.Fatalf("每次创建写 1 条审计：%d", n)
	}
	// 同前缀同级别重复：409；同前缀不同级别可以并存
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: time.Hour, Note: "测试"}); errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("重复应 409：%v", err)
	}
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 5, TTL: 2 * time.Hour, Note: "测试"}); err != nil {
		t.Fatalf("不同级别可并存：%v", err)
	}
}

func TestCreateDefenseRuleRespectsExemptionsAndCapPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	if _, err := svc.CreateExemption(ctx, DefenseExemptionInput{Prefix: "198.51.100.0/24", Note: "探针"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"198.51.100.50", "198.51.100.0/24", "198.51.0.0/16"} {
		if f := exFields(t, errOf(svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: p, Level: 4, TTL: time.Hour, Note: "测试"}))); !strings.Contains(f["prefix"], "豁免") {
			t.Errorf("%s 与豁免重叠应 422：%v", p, f)
		}
	}
	e.mustExec(t, ctx, `
		INSERT INTO node_defense_rules (prefix, level, reason, origin, status, ttl_seconds, created_at, expires_at, activated_at)
		SELECT ('100.64.' || (i / 250) || '.' || (i % 250 + 1) || '/32')::cidr, 4, 1, 'manual', 'active', 3600, ?::timestamptz,
		       ?::timestamptz + interval '1 hour', ?::timestamptz FROM generate_series(0, ?) AS i`, svc.now(), svc.now(), svc.now(), DefenseRuleMax-1)
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: time.Hour, Note: "测试"}); errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("满额应 409：%v", err)
	}
	// 到期的不占名额
	e.mustExec(t, ctx, `UPDATE node_defense_rules SET created_at = ?::timestamptz - interval '2 hours', expires_at = ?::timestamptz - interval '1 minute' WHERE prefix = '100.64.0.1/32'`, svc.now(), svc.now())
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: time.Hour, Note: "测试"}); err != nil {
		t.Fatalf("已到期的不占名额：%v", err)
	}
}

// 创建即签发；内容没变不重发；超过 6 小时重发一次（剩余 TTL 重新对齐）；撤销与到期后新包里没有这条。
func TestPublishLifecyclePG(t *testing.T) {
	svc, _, ctx, _ := newRulesEnv(t)
	t0 := svc.now()
	if res, err := svc.PublishDefenseRules(ctx); err != nil || res.Changed || res.Seq != 0 {
		t.Fatalf("从没有规则：什么都不发：%+v %v", res, err)
	}
	if _, ok, _ := svc.CurrentDefenseBundle(ctx); ok {
		t.Fatal("从没有规则不该有规则包")
	}
	r, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: 12 * time.Hour, Note: "测试"})
	if err != nil {
		t.Fatal(err)
	}
	b, info := currentBundle(t, svc, ctx)
	got, ok := findRule(b, "203.0.113.9/32")
	if info.Seq != 1 || len(b.Rules) != 1 || !ok || got.Level != 4 || got.TTL != 12*time.Hour || got.ID != uint64(r.ID) || got.Reason != RuleReasonManual {
		t.Fatalf("seq=%d rules=%+v", info.Seq, b.Rules)
	}
	if info.Manual != 1 || info.Auto != 0 || info.Policy != 0 || info.PolicyMode != DefenseModeMonitor {
		t.Fatalf("摘要：%+v", info)
	}

	if res, err := svc.PublishDefenseRules(ctx); err != nil || res.Changed || res.Seq != 1 {
		t.Fatalf("没变不该重发：%+v %v", res, err)
	}
	clockAt(svc, t0.Add(5*time.Hour+59*time.Minute))
	if res, err := svc.PublishDefenseRules(ctx); err != nil || res.Changed {
		t.Fatalf("不到 6 小时不重发：%+v %v", res, err)
	}
	clockAt(svc, t0.Add(7*time.Hour))
	if res, err := svc.PublishDefenseRules(ctx); err != nil || !res.Changed || res.Seq != 2 {
		t.Fatalf("满 6 小时应重发：%+v %v", res, err)
	}
	b, _ = currentBundle(t, svc, ctx)
	if got, _ := findRule(b, "203.0.113.9/32"); got.TTL != 5*time.Hour {
		t.Fatalf("重发后剩余 TTL 应是 5 小时：%v", got.TTL)
	}

	if err := svc.RevokeDefenseRule(ctx, r.ID, "撤销"); err != nil {
		t.Fatal(err)
	}
	b, info = currentBundle(t, svc, ctx)
	if info.Seq != 3 || len(b.Rules) != 0 {
		t.Fatalf("撤销后新包应为空：seq=%d %+v", info.Seq, b.Rules)
	}

	// 到期：马上到期（不足 1 分钟）的不下发，到期后被清扫
	r2, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.20", Level: 4, TTL: time.Hour, Note: "测试"})
	if err != nil {
		t.Fatal(err)
	}
	clockAt(svc, svc.now().Add(time.Hour-30*time.Second))
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.21", Level: 4, TTL: time.Hour, Note: "测试"}); err != nil { // 内容变了，触发重新编译
		t.Fatal(err)
	}
	b, _ = currentBundle(t, svc, ctx)
	if _, ok := findRule(b, "203.0.113.20/32"); ok {
		t.Fatalf("剩 30 秒的规则不值得下发：%+v", b.Rules)
	}
	if _, ok := findRule(b, "203.0.113.21/32"); !ok {
		t.Fatalf("新规则应下发：%+v", b.Rules)
	}
	clockAt(svc, svc.now().Add(time.Hour))
	if _, err := svc.PublishDefenseRules(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListDefenseRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range list {
		if l.ID == r2.ID && l.Status != RuleStatusExpired {
			t.Fatalf("到期的规则应标 expired：%+v", l)
		}
	}
}

// 规则与豁免重叠：整条不下发并写进摘要的说明；豁免读不出来则整次编译放弃，旧包原样保留。
func TestPublishRespectsExemptionsAndAbortsOnReadFailurePG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	r, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: 3 * time.Hour, Note: "测试"})
	if err != nil {
		t.Fatal(err)
	}
	keep, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "198.51.100.7", Level: 4, TTL: 3 * time.Hour, Note: "测试"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateExemption(ctx, DefenseExemptionInput{Prefix: "203.0.113.0/24", Note: "后来才登记"}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.PublishDefenseRules(ctx)
	if err != nil || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	b, info := currentBundle(t, svc, ctx)
	if _, ok := findRule(b, "203.0.113.9/32"); ok {
		t.Fatal("与豁免重叠的规则不该下发")
	}
	if _, ok := findRule(b, "198.51.100.7/32"); !ok || info.Skipped != 1 || len(info.Notes) == 0 || !strings.Contains(info.Notes[0], fmt.Sprintf("#%d", r.ID)) {
		t.Fatalf("另一条照常下发；摘要应记 1 条被跳过：skipped=%d notes=%v", info.Skipped, info.Notes)
	}
	_ = keep

	// 读豁免失败：整次放弃。表改名后任何读豁免的语句都失败。
	before := info.Seq
	e.mustExec(t, ctx, `ALTER TABLE node_defense_exemptions RENAME TO node_defense_exemptions_gone`)
	e.mustExec(t, ctx, `SAVEPOINT broken`)
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.114.9", Level: 4, TTL: time.Hour, Note: "测试"}); err == nil {
		t.Fatal("读不到豁免时不该建规则")
	}
	e.mustExec(t, ctx, `ROLLBACK TO SAVEPOINT broken`)
	if _, err := svc.PublishDefenseRules(ctx); err == nil {
		t.Fatal("读不到豁免时不该签发")
	}
	e.mustExec(t, ctx, `ROLLBACK TO SAVEPOINT broken`)
	e.mustExec(t, ctx, `ALTER TABLE node_defense_exemptions_gone RENAME TO node_defense_exemptions`)
	if _, after := currentBundle(t, svc, ctx); after.Seq != before {
		t.Fatalf("放弃的编译不该动旧包：%d → %d", before, after.Seq)
	}
}

const cnTable = "1.0.0.0\t1.0.3.255\t37963\tCN\tALIBABA-CN-NET\n" +
	"1.0.8.0\t1.0.8.255\t45090\tCN\tTENCENT-NET\n" +
	"1.0.16.0\t1.0.16.255\t4134\tCN\tCHINANET-BACKBONE\n" +
	"8.8.8.0\t8.8.8.255\t15169\tUS\tGOOGLE\n" +
	"2001:db8::\t2001:db8:0:ffff:ffff:ffff:ffff:ffff\t37963\tCN\tALIBABA-CN-NET\n"

func loadCNTable(t *testing.T, svc *Service, sha string) {
	t.Helper()
	loadTable(t, svc, cnTable, sha)
}

func loadTable(t *testing.T, svc *Service, data, sha string) {
	t.Helper()
	tb, err := ipintel.ParseIP2ASN(strings.NewReader(data), ipintel.DefaultParseLimits)
	if err != nil {
		t.Fatal(err)
	}
	svc.nodes.(*testNodes).setIntel(tb, sha)
}

func policyRules(b defrules.Bundle) []defrules.Rule {
	var out []defrules.Rule
	for _, r := range b.Rules {
		if r.Reason&^defrules.ReasonObserve == RuleReasonPolicyCN {
			out = append(out, r)
		}
	}
	return out
}

// 策略：只展开国内机房（高把握）；运营商、海外机房不碰；monitor 时每条带「只观察」位；豁免从大网段里切掉。
func TestPolicyCompilePG(t *testing.T) {
	svc, _, ctx, _ := newRulesEnv(t)
	loadCNTable(t, svc, "sha-1")
	// 触发一次编译：随便建一条显式规则
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: time.Hour, Note: "测试"}); err != nil {
		t.Fatal(err)
	}
	b, info := currentBundle(t, svc, ctx)
	pr := policyRules(b)
	want := map[string]bool{"1.0.0.0/22": true, "1.0.8.0/24": true, "2001:db8::/48": true}
	if len(pr) != 3 || info.Policy != 3 || info.PolicyMode != DefenseModeMonitor {
		t.Fatalf("策略前缀：%+v policy=%d", pr, info.Policy)
	}
	for _, r := range pr {
		if !want[r.Prefix.String()] || r.Level != 4 || r.TTL != policyRuleTTL || r.Reason&defrules.ReasonObserve == 0 || r.ID <= policyRuleIDBase {
			t.Errorf("策略规则不对：%+v", r)
		}
	}
	for _, no := range []string{"1.0.16.0/24", "8.8.8.0/24"} {
		if _, ok := findRule(b, no); ok {
			t.Errorf("%s 不是国内机房，不该进策略", no)
		}
	}

	// 豁免切除：登记一个落在 1.0.0.0/22 里的豁免，下一版里这一小段让出来，其余仍在
	if _, err := svc.CreateExemption(ctx, DefenseExemptionInput{Prefix: "1.0.1.128/25", Note: "自家入口"}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.PublishDefenseRules(ctx)
	if err != nil || !res.Changed {
		t.Fatalf("豁免变了应出新包：%+v %v", res, err)
	}
	b, _ = currentBundle(t, svc, ctx)
	hole := netip.MustParsePrefix("1.0.1.128/25")
	for _, r := range b.Rules {
		if r.Prefix.Overlaps(hole) {
			t.Fatalf("规则 %s 盖住了豁免 %s", r.Prefix, hole)
		}
	}
	for _, p := range []string{"1.0.0.0/24", "1.0.1.0/25", "1.0.2.0/23", "1.0.8.0/24"} {
		if _, ok := findRule(b, p); !ok {
			t.Errorf("切除后应保留 %s", p)
		}
	}

	// 显式规则整段覆盖的策略前缀不重复下发；显式规则落在策略前缀里则两条并存（最长前缀匹配会先命中显式的）
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "1.0.8.0/24", Level: 4, TTL: time.Hour, Note: "测试"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "1.0.0.77", Level: 4, TTL: time.Hour, Note: "测试"}); err != nil {
		t.Fatal(err)
	}
	b, _ = currentBundle(t, svc, ctx)
	n := 0
	for _, r := range b.Rules {
		if r.Prefix == netip.MustParsePrefix("1.0.8.0/24") {
			n++
			if r.Reason != RuleReasonManual {
				t.Fatalf("同前缀应只留显式规则：%+v", r)
			}
		}
	}
	if n != 1 {
		t.Fatalf("1.0.8.0/24 应只出现一次：%d", n)
	}
	if _, ok := findRule(b, "1.0.0.77/32"); !ok {
		t.Fatal("落在策略前缀里的显式规则也要下发")
	}

	// 关掉策略：策略前缀全部消失
	if _, err := svc.UpdateDefensePolicyCN(ctx, DefenseModeOff, "先关掉看看", EnforceAck{}); err != nil {
		t.Fatal(err)
	}
	b, info = currentBundle(t, svc, ctx)
	if len(policyRules(b)) != 0 || info.PolicyMode != DefenseModeOff {
		t.Fatalf("策略关闭后不该有策略前缀：%+v", info)
	}
}

func TestPolicyEnforceGateAndAuditPG(t *testing.T) {
	svc, e, ctx, admin := newRulesEnv(t)
	loadCNTable(t, svc, "sha-2")
	if f := exFields(t, errOf(svc.UpdateDefensePolicyCN(ctx, "bogus", "", EnforceAck{}))); f["mode"] == "" || f["note"] != "" {
		t.Fatalf("应只报取值，原因选填：%v", f)
	}
	if f := exFields(t, errOf(svc.UpdateDefensePolicyCN(ctx, DefenseModeOff, strings.Repeat("字", 201), EnforceAck{}))); f["note"] == "" {
		t.Fatal("原因过长应 422")
	}
	// 还没观察满 30 天：是警告等级。没按等级确认 409；确认了但没写原因 422
	_, err := svc.UpdateDefensePolicyCN(ctx, DefenseModeEnforce, "上线", EnforceAck{})
	if ae := errs.As(err); ae == nil || ae.Code != errs.Conflict || !strings.Contains(ae.Message, "3 级") {
		t.Fatalf("没确认风险等级应 409：%v", err)
	}
	if f := exFields(t, errOf(svc.UpdateDefensePolicyCN(ctx, DefenseModeEnforce, " ", EnforceAck{Level: RiskWarning}))); f["note"] == "" {
		t.Fatalf("警告等级没写原因应 422：%v", f)
	}
	if p, _ := svc.DefensePolicyCN(ctx); p.Mode != DefenseModeMonitor || p.Revision != 1 {
		t.Fatalf("失败的请求不该改策略：%+v", p)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ?`, ActionDefensePolicy); n != 0 {
		t.Fatalf("失败的请求不该写审计：%d", n)
	}
	// 观察满 30 天且没有认证成功的机房来源：可以
	e.mustExec(t, ctx, `INSERT INTO node_defense_observation (id, started_at) VALUES (true, ?::timestamptz)
		ON CONFLICT (id) DO UPDATE SET started_at = EXCLUDED.started_at`, svc.now().Add(-31*24*time.Hour))
	p, err := svc.UpdateDefensePolicyCN(ctx, DefenseModeEnforce, " 回放干净，上线 ", EnforceAck{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != DefenseModeEnforce || p.Revision != 2 || p.Note != "回放干净，上线" || p.UpdatedBy == nil || *p.UpdatedBy != admin {
		t.Fatalf("%+v", p)
	}
	var data string
	if err := e.row(ctx, `SELECT data::text FROM audit_events WHERE action = ? AND actor_id = ?`, ActionDefensePolicy, admin).Scan(&data); err != nil ||
		!strings.Contains(data, "enforce") || !strings.Contains(data, "monitor") || !strings.Contains(data, "回放干净") {
		t.Fatalf("审计应带前后值与原因：%s %v", data, err)
	}
	// enforce 的策略规则不带「只观察」位
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: time.Hour, Note: "测试"}); err != nil {
		t.Fatal(err)
	}
	b, _ := currentBundle(t, svc, ctx)
	pr := policyRules(b)
	if len(pr) == 0 {
		t.Fatal("应有策略前缀")
	}
	for _, r := range pr {
		if r.Reason&defrules.ReasonObserve != 0 {
			t.Fatalf("enforce 的策略规则不该带只观察位：%+v", r)
		}
	}
	// 同模式再提交：不推进修订号，不写审计
	if p2, err := svc.UpdateDefensePolicyCN(ctx, DefenseModeEnforce, "重复", EnforceAck{}); err != nil || p2.Revision != 2 {
		t.Fatalf("同模式应无变化：%+v %v", p2, err)
	}
	// 降回 monitor 不需要闸门
	if _, err := svc.UpdateDefensePolicyCN(ctx, DefenseModeMonitor, "回退", EnforceAck{}); err != nil {
		t.Fatal(err)
	}
	// 闸门不通过的另一种情形：有认证成功过的国内机房来源没被豁免
	e.mustExec(t, ctx, `INSERT INTO node_defense_auth_sources (source, kind, confidence, domestic, asn, as_name, country, first_seen, last_seen)
		VALUES ('1.0.0.9', 'datacenter', 'high', true, 37963, 'ALIBABA-CN-NET', 'CN', ?::timestamptz, ?::timestamptz)`, svc.now().Add(-time.Hour), svc.now().Add(-time.Hour))
	e.mustExec(t, ctx, `UPDATE node_defense_auth_sources SET last_seen = ?::timestamptz - interval '10 days' WHERE source = '1.0.0.9'`, svc.now())
	// 现在是危险等级：缺确认语 422；全齐可以手动开，审计记下风险等级 4
	if f := exFields(t, errOf(svc.UpdateDefensePolicyCN(ctx, DefenseModeEnforce, "再试", EnforceAck{Level: RiskDanger}))); f["confirm_text"] == "" {
		t.Fatalf("危险等级缺确认语应 422：%v", f)
	}
	if p, err := svc.UpdateDefensePolicyCN(ctx, DefenseModeEnforce, "知道风险，手动开", EnforceAck{Level: RiskDanger, ConfirmText: RiskDangerConfirmText}); err != nil || p.Mode != DefenseModeEnforce {
		t.Fatalf("危险等级确认齐了应能手动开：%+v %v", p, err)
	}
	var risky string
	if err := e.row(ctx, `SELECT data::text FROM audit_events WHERE action = ? AND data->>'reason' = '知道风险，手动开'`, ActionDefensePolicy).Scan(&risky); err != nil || !strings.Contains(risky, `"risk_level": 4`) {
		t.Fatalf("审计应记风险等级 4：%s %v", risky, err)
	}
}

func insertPending(t *testing.T, svc *Service, ctx context.Context, prefix string, level int16, ttl time.Duration) int64 {
	t.Helper()
	now := svc.now().UTC().Truncate(time.Microsecond)
	id, ok, err := svc.repo.InsertDefenseRule(ctx, repo.DefenseRuleRow{Prefix: prefix, Level: level, Reason: RuleReasonRepeat, Origin: RuleOriginAuto,
		Status: RuleStatusPending, Evidence: `[{"code":"score","points":90}]`, Strikes: 4, TTLSeconds: int32(ttl / time.Second), CreatedAt: now, ExpiresAt: now.Add(defenseProposalTTL)})
	if err != nil || !ok {
		t.Fatalf("插入提议：%v %v", ok, err)
	}
	return id
}

// 自动提议的 L5 必须经人确认才生效；确认可以改有效期（受级别界限约束）；处理过的、过期的、与豁免重叠的都不能再确认。
func TestConfirmAndRevokeProposalPG(t *testing.T) {
	svc, e, ctx, admin := newRulesEnv(t)
	id := insertPending(t, svc, ctx, "203.0.113.9/32", 5, 7*24*time.Hour)
	// 提议不在规则包里
	if _, err := svc.PublishDefenseRules(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := svc.CurrentDefenseBundle(ctx); ok {
		t.Fatal("待确认的提议不该下发")
	}
	if _, err := svc.ConfirmDefenseRule(ctx, id, 10*time.Minute, "确认"); exFields(t, err)["ttl"] == "" {
		t.Fatal("L5 有效期不到 1 小时应 422")
	}
	// 确认与撤销的原因选填（11-10 起）：超长在碰库之前就 422，提议仍是待确认。
	if _, err := svc.ConfirmDefenseRule(ctx, id, 0, strings.Repeat("改", 201)); exFields(t, err)["note"] == "" {
		t.Fatal("确认原因超过 200 字应 422")
	}
	if err := svc.RevokeDefenseRule(ctx, id, strings.Repeat("改", 201)); exFields(t, err)["note"] == "" {
		t.Fatal("撤销原因超过 200 字应 422")
	}
	if st, ok, err := svc.repo.GetDefenseRule(ctx, id); err != nil || !ok || st.Status != RuleStatusPending {
		t.Fatalf("校验失败不该动提议：%+v %v %v", st, ok, err)
	}
	if _, err := svc.ConfirmDefenseRule(ctx, id+999, 0, "确认"); errs.As(err) == nil || errs.As(err).Code != errs.NotFound {
		t.Fatalf("不存在应 404：%v", err)
	}
	got, err := svc.ConfirmDefenseRule(ctx, id, 3*24*time.Hour, "确认长期封禁")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != RuleStatusActive || got.TTL != 72*time.Hour || !got.ExpiresAt.Equal(svc.now().Add(72*time.Hour)) || got.ConfirmedBy == nil || *got.ConfirmedBy != admin {
		t.Fatalf("%+v", got)
	}
	b, _ := currentBundle(t, svc, ctx)
	if r, ok := findRule(b, "203.0.113.9/32"); !ok || r.Level != 5 || r.TTL != 72*time.Hour {
		t.Fatalf("确认后应以 L5 下发：%+v", b.Rules)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND actor_id = ?`, ActionDefenseRuleConfirm, admin); n != 1 {
		t.Fatalf("确认写 1 条审计：%d", n)
	}
	// 原因进审计的 reason 键（审计列表的原因列读的就是它）
	var confirmedData string
	if err := e.row(ctx, `SELECT data::text FROM audit_events WHERE action = ? AND actor_id = ?`, ActionDefenseRuleConfirm, admin).Scan(&confirmedData); err != nil ||
		!strings.Contains(confirmedData, `"reason": "确认长期封禁"`) {
		t.Fatalf("确认审计要带原因：%s %v", confirmedData, err)
	}
	if _, err := svc.ConfirmDefenseRule(ctx, id, 0, "确认"); errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("处理过的再确认应 409：%v", err)
	}

	// 过期的提议
	id2 := insertPending(t, svc, ctx, "203.0.113.30/32", 5, 24*time.Hour)
	clockAt(svc, svc.now().Add(defenseProposalTTL+time.Minute))
	if _, err := svc.ConfirmDefenseRule(ctx, id2, 0, "确认"); errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("过期的提议应 409：%v", err)
	}

	// 确认时发现与豁免重叠
	id3 := insertPending(t, svc, ctx, "198.51.100.9/32", 5, 24*time.Hour)
	if _, err := svc.CreateExemption(ctx, DefenseExemptionInput{Prefix: "198.51.100.0/24", Note: "探针"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmDefenseRule(ctx, id3, 0, "确认"); errs.As(err) == nil || errs.As(err).Code != errs.Conflict || !strings.Contains(errs.As(err).Message, "豁免") {
		t.Fatalf("与豁免重叠不能确认：%v", err)
	}

	// 驳回（撤销）待确认的提议；再撤销 404
	id4 := insertPending(t, svc, ctx, "203.0.113.40/32", 5, 24*time.Hour)
	if err := svc.RevokeDefenseRule(ctx, id4, "误判，先放行"); err != nil {
		t.Fatal(err)
	}
	var revokedData string
	if err := e.row(ctx, `SELECT data::text FROM audit_events WHERE action = ? AND data->>'rule_id' = ?`, ActionDefenseRuleRevoke, fmt.Sprint(id4)).Scan(&revokedData); err != nil ||
		!strings.Contains(revokedData, `"reason": "误判，先放行"`) {
		t.Fatalf("撤销审计要带原因：%s %v", revokedData, err)
	}
	if err := svc.RevokeDefenseRule(ctx, id4, "撤销"); errs.As(err) == nil || errs.As(err).Code != errs.NotFound {
		t.Fatalf("再撤销应 404：%v", err)
	}
	if _, err := svc.ConfirmDefenseRule(ctx, id4, 0, "确认"); errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("驳回后不能再确认：%v", err)
	}
	// 列表：待确认的排在前面；撤销的仍可见
	id5 := insertPending(t, svc, ctx, "203.0.113.50/32", 5, 24*time.Hour)
	list, err := svc.ListDefenseRules(ctx)
	if err != nil || len(list) == 0 || list[0].ID != id5 || list[0].Status != RuleStatusPending {
		t.Fatalf("待确认的在前：%+v %v", list, err)
	}
	seen := false
	for _, l := range list {
		if l.ID == id4 && l.Status == RuleStatusRevoked {
			seen = true
		}
	}
	if !seen {
		t.Fatal("最近撤销的应仍可见")
	}
}

// cloneForTest 造一个共用同一份库、事务与审计的兄弟实例（模拟重启后的进程或另一台面板），不带封存器与运行态缓存。
func cloneForTest(s *Service) *Service {
	return &Service{repo: s.repo, tx: s.tx, audit: s.audit, now: s.now, nodes: s.nodes, class: s.class}
}

// 规则包版本只随编译结果变：认证成功过的来源不是豁免，新出现的来源不推进版本，也不挡住盖着它的规则；人工豁免盖住了规则才推进。
func TestPublishIgnoresAuthSourcesPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: 12 * time.Hour, Note: "测试"}); err != nil {
		t.Fatal(err)
	}
	_, info := currentBundle(t, svc, ctx)
	learn := func(src string) {
		e.mustExec(t, ctx, `INSERT INTO node_defense_auth_sources (source, kind, confidence, domestic, asn, as_name, country, first_seen, last_seen)
			VALUES (?, 'datacenter', 'high', true, 37963, 'ALIBABA-CN-NET', 'CN', ?::timestamptz, ?::timestamptz)`, src, svc.now().Add(-time.Hour), svc.now().Add(-time.Minute))
	}
	learn("198.51.100.7")
	if res, err := svc.PublishDefenseRules(ctx); err != nil || res.Changed || res.Seq != info.Seq {
		t.Fatalf("无关的认证来源不该推进版本：%+v %v", res, err)
	}
	learn("203.0.113.9")
	if res, err := svc.PublishDefenseRules(ctx); err != nil || res.Changed || res.Seq != info.Seq {
		t.Fatalf("认证成功过的来源不是豁免，盖着它的规则照发、版本不变：%+v %v", res, err)
	}
	if _, err := svc.CreateExemption(ctx, DefenseExemptionInput{Prefix: "203.0.113.0/24", Note: "人工登记"}); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.PublishDefenseRules(ctx); err != nil || !res.Changed || res.Seq != info.Seq+1 {
		t.Fatalf("人工豁免盖住规则应推进版本：%+v %v", res, err)
	}
	if b, _ := currentBundle(t, svc, ctx); len(b.Rules) != 0 {
		t.Fatalf("被豁免的规则不该下发：%+v", b.Rules)
	}
}

// 永久 L5：面板上不到期（库里记 9999-12-31），节点包里仍按最长 30 天下发，过了多久重签都续满；L4 不能永久。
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
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_rules WHERE permanent AND level = 5`); n != 1 {
		t.Fatalf("库里应记 permanent：%d", n)
	}
	if b, _ := currentBundle(t, svc, ctx); len(b.Rules) != 1 || b.Rules[0].TTL != defrules.MaxTTL {
		t.Fatalf("节点包里应按最长 30 天下发：%+v", b.Rules)
	}
	// 400 天后：没到期，重签的包仍续满 30 天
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
	// 普通 L5 不带 permanent
	r2, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "198.51.100.0/24", Level: 5, TTL: 2 * time.Hour})
	if err != nil || r2.Permanent {
		t.Fatalf("普通 L5 不该是永久：%+v %v", r2, err)
	}
}

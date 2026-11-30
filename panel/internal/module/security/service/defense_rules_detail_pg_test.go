package service

// 规则下发的细节边界（defense_compile.go / defense_rules.go / defense_decide.go）：
// 纯函数、读豁免失败、最终核对、容量上限、哈希覆盖面、配置纪元、列表窗口、决策的限额与排序。
// 这些都是变异检查（docs/node-defense/mutate-rules-panel.sh）揪出来没人盯着的地方。

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/defprofile"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

func prefixStrings(ps []netip.Prefix) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.String()
	}
	return out
}

// 比 /12 宽的策略前缀拆成 /12（IPv6 拆成 /24）；已经够窄的原样；比协议下限（IPv4 /8、IPv6 /16）还宽的丢掉。
func TestSplitWidePolicyPrefixes(t *testing.T) {
	got := splitWide([]netip.Prefix{
		netip.MustParsePrefix("1.0.0.0/10"),
		netip.MustParsePrefix("2.0.0.0/12"),
		netip.MustParsePrefix("3.0.0.0/24"),
		netip.MustParsePrefix("4.0.0.0/7"),
		netip.MustParsePrefix("2001:d000::/20"),
		netip.MustParsePrefix("2002:100::/24"),
		netip.MustParsePrefix("2400::/15"),
	})
	want := []string{"1.0.0.0/12", "1.16.0.0/12", "1.32.0.0/12", "1.48.0.0/12", "2.0.0.0/12", "3.0.0.0/24"}
	for i := 0; i < 16; i++ {
		want = append(want, fmt.Sprintf("2001:d%x00::/24", i))
	}
	want = append(want, "2002:100::/24")
	if g := prefixStrings(got); strings.Join(g, " ") != strings.Join(want, " ") {
		t.Fatalf("拆分结果不对：\n got %v\nwant %v", g, want)
	}
}

func TestCoveredByWiderOrEqualPrefix(t *testing.T) {
	set := map[netip.Prefix]struct{}{netip.MustParsePrefix("1.0.0.0/22"): {}, netip.MustParsePrefix("2001:db8::/32"): {}}
	for p, want := range map[string]bool{
		"1.0.0.0/22": true, "1.0.0.0/24": true, "1.0.3.0/24": true, "1.0.3.7/32": true,
		"1.0.4.0/24": false, "1.0.0.0/21": false, "9.9.9.0/24": false,
		"2001:db8:1::/48": true, "2001:db9::/48": false,
	} {
		if got := coveredBy(netip.MustParsePrefix(p), set); got != want {
			t.Errorf("coveredBy(%s)=%v，应为 %v", p, got, want)
		}
	}
	if coveredBy(netip.MustParsePrefix("1.0.0.0/24"), nil) {
		t.Error("空集合不覆盖任何前缀")
	}
}

// 策略只认「国内、机房、高把握」：中等把握的机房、海外高把握机房、国内运营商都不进策略。
func TestMatchCNDatacenter(t *testing.T) {
	for name, tc := range map[string]struct {
		in   ipintel.Info
		want bool
	}{
		"国内厂商机房":   {ipintel.Info{ASN: 37963, Country: "CN", Name: "ALIBABA-CN-NET"}, true},
		"国内中等把握机房": {ipintel.Info{ASN: 64500, Country: "CN", Name: "SOME-HOSTING-LTD"}, false},
		"海外高把握机房":  {ipintel.Info{ASN: 14618, Country: "US", Name: "AMAZON-AES"}, false},
		"国内运营商":    {ipintel.Info{ASN: 4134, Country: "CN", Name: "CHINANET-BACKBONE"}, false},
		"国内未知":     {ipintel.Info{ASN: 64501, Country: "CN", Name: "XYZ"}, false},
		"没有国家的高把握": {ipintel.Info{ASN: 37963, Name: "ALIBABA-CN-NET"}, false},
	} {
		if got := matchCNDatacenter(tc.in); got != tc.want {
			t.Errorf("%s：得 %v，应为 %v", name, got, tc.want)
		}
	}
}

// 规则的证据：第一条是总分，其余按分数从高到低，没有分数的不要，最多再留 decideEvidence 条。
func TestEvidenceFromScoreAndCap(t *testing.T) {
	few := evidenceFrom(defprofile.Result{Score: 91, Band: defprofile.BandSevere, Evidence: []defprofile.Evidence{
		{Code: "a", Points: 5}, {Code: "zero", Points: 0}, {Code: "b", Points: 30}, {Code: "neg", Points: -3},
	}})
	if len(few) != 3 || few[0].Code != "score" || few[0].Points != 91 || few[0].Detail != string(defprofile.BandSevere) || few[1].Code != "b" || few[2].Code != "a" {
		t.Fatalf("总分在前，其余按分数降序且不含零分和负分：%+v", few)
	}
	var many []defprofile.Evidence
	for i := 1; i <= decideEvidence+4; i++ {
		many = append(many, defprofile.Evidence{Code: fmt.Sprintf("e%02d", i), Points: i})
	}
	got := evidenceFrom(defprofile.Result{Score: 99, Evidence: many})
	if len(got) != decideEvidence+1 {
		t.Fatalf("总分加最多 %d 条：%d", decideEvidence, len(got))
	}
	for i := 1; i < len(got)-1; i++ {
		if got[i].Points < got[i+1].Points {
			t.Fatalf("应按分数降序：%+v", got)
		}
	}
	if got[1].Code != fmt.Sprintf("e%02d", decideEvidence+4) {
		t.Fatalf("留下的应是分数最高的：%+v", got)
	}
}

// 来源键：IPv4 是 /32，IPv6 取所在 /64，IPv4 映射地址按 IPv4 算。
func TestSourcePrefixOf(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.9":          "203.0.113.9/32",
		"::ffff:203.0.113.9":   "203.0.113.9/32",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
		"fe80::1%eth0":         "fe80::/64",
	} {
		if got := sourcePrefixOf(netip.MustParseAddr(in)); got.String() != want {
			t.Errorf("%s → %s，应为 %s", in, got, want)
		}
	}
}

// 读不到豁免：显式规则、策略两条路径都必须整个放弃，而不是当作「没有豁免」继续编。
func TestCompileAbortsWhenExemptionsUnreadablePG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	now := svc.now().UTC()
	loadCNTable(t, svc, "sha-abort")
	e.mustExec(t, ctx, `ALTER TABLE node_defense_exemptions RENAME TO node_defense_exemptions_gone`)
	e.mustExec(t, ctx, `SAVEPOINT broken`)
	in := compileInputs{
		rules: []repo.DefenseRuleRow{{ID: 1, Prefix: "203.0.113.9/32", Level: 4, Reason: RuleReasonManual, Origin: RuleOriginManual, ExpiresAt: now.Add(time.Hour)}},
	}
	if _, err := svc.compile(ctx, in, now); err == nil {
		t.Fatal("读不到豁免时显式规则的编译必须放弃")
	}
	e.mustExec(t, ctx, `ROLLBACK TO SAVEPOINT broken`)
	var out compiledBundle
	pin := compileInputs{policyMode: DefenseModeEnforce, table: intelTable(ctx, svc)}
	if err := svc.compilePolicy(ctx, pin, nil, &out); err == nil {
		t.Fatal("读不到豁免时策略的编译必须放弃")
	}
	if len(out.rules) != 0 || out.policy != 0 {
		t.Fatalf("放弃时不该留下半份规则：%+v", out)
	}
	e.mustExec(t, ctx, `ROLLBACK TO SAVEPOINT broken`)
}

// 编译输入里的豁免是旧的、库里刚登记了新豁免：策略前缀在最终核对时被剔掉，并计入跳过数与摘要。
func TestCompilePolicyFinalExemptionCheckPG(t *testing.T) {
	svc, _, ctx, _ := newRulesEnv(t)
	loadCNTable(t, svc, "sha-final")
	if _, err := svc.CreateExemption(ctx, DefenseExemptionInput{Prefix: "1.0.1.128/25", Note: "编译期间才登记"}); err != nil {
		t.Fatal(err)
	}
	var out compiledBundle
	if err := svc.compilePolicy(ctx, compileInputs{policyMode: DefenseModeEnforce, table: intelTable(ctx, svc)}, nil, &out); err != nil {
		t.Fatal(err)
	}
	hole := netip.MustParsePrefix("1.0.1.128/25")
	for _, r := range out.rules {
		if r.Prefix.Overlaps(hole) {
			t.Fatalf("规则 %s 盖住了新登记的豁免", r.Prefix)
		}
	}
	if out.policy != 2 || out.skipped != 1 || len(out.notes) != 1 || !strings.Contains(out.notes[0], "最终核对") {
		t.Fatalf("应剩 2 条、跳过 1 条并写进摘要：policy=%d skipped=%d notes=%v", out.policy, out.skipped, out.notes)
	}
	for _, r := range out.rules {
		if r.TTL != 24*time.Hour || r.Level != DefenseLevelTemp {
			t.Fatalf("策略规则是 24 小时的 L4：%+v", r)
		}
	}
}

// 策略前缀里混进了不是公网单播的（内网、组播）：不下发，计入跳过。
func TestCompilePolicySkipsNonPublicPrefixesPG(t *testing.T) {
	svc, _, ctx, _ := newRulesEnv(t)
	loadTable(t, svc, "10.0.0.0\t10.0.0.255\t37963\tCN\tALIBABA-CN-NET\n"+
		"224.0.0.0\t224.0.0.255\t37963\tCN\tALIBABA-CN-NET\n"+
		"1.0.8.0\t1.0.8.255\t45090\tCN\tTENCENT-NET\n", "sha-nonpublic")
	var out compiledBundle
	if err := svc.compilePolicy(ctx, compileInputs{policyMode: DefenseModeEnforce, table: intelTable(ctx, svc)}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.policy != 1 || out.skipped != 2 || len(out.rules) != 1 || out.rules[0].Prefix != netip.MustParsePrefix("1.0.8.0/24") {
		t.Fatalf("只该留公网那条：%+v", out)
	}
}

// 策略展开超过 6 万条：整个策略不下发（不下发半份），恰好等于上限则下发。
func TestCompilePolicyCapPG(t *testing.T) {
	svc, _, ctx, _ := newRulesEnv(t)
	build := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			start := uint32(0x01000000) + uint32(i)*512 // 隔一个 /24 放一个，互不相邻
			a := netip.AddrFrom4([4]byte{byte(start >> 24), byte(start >> 16), byte(start >> 8), 0})
			z := netip.AddrFrom4([4]byte{byte(start >> 24), byte(start >> 16), byte(start >> 8), 255})
			fmt.Fprintf(&b, "%s\t%s\t37963\tCN\tALIBABA-CN-NET\n", a, z)
		}
		return b.String()
	}
	loadTable(t, svc, build(60001), "sha-cap-over")
	var out compiledBundle
	if err := svc.compilePolicy(ctx, compileInputs{policyMode: DefenseModeEnforce, table: intelTable(ctx, svc)}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.policy != 0 || len(out.rules) != 0 || len(out.notes) != 1 || !strings.Contains(out.notes[0], "不下发半份") {
		t.Fatalf("超限必须整个不下发：policy=%d notes=%v", out.policy, out.notes)
	}
	loadTable(t, svc, build(60000), "sha-cap-exact")
	out = compiledBundle{}
	if err := svc.compilePolicy(ctx, compileInputs{policyMode: DefenseModeEnforce, table: intelTable(ctx, svc)}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.policy != 60000 || len(out.notes) != 0 {
		t.Fatalf("恰好等于上限应下发：policy=%d notes=%v", out.policy, out.notes)
	}
}

// 规则的到期时间或签名密钥变了，哈希就变：不能把旧包当「没变」继续发。
func TestPublishRegeneratesWhenExpiryOrKeyChangesPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	if _, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: "203.0.113.9", Level: 4, TTL: 2 * time.Hour, Note: "测试"}); err != nil {
		t.Fatal(err)
	}
	e.mustExec(t, ctx, `UPDATE node_defense_rules SET expires_at = expires_at + interval '30 minutes'`)
	res, err := svc.PublishDefenseRules(ctx)
	if err != nil || !res.Changed || res.Seq != 2 {
		t.Fatalf("到期时间变了应出新包：%+v %v", res, err)
	}
	if b, _ := currentBundle(t, svc, ctx); b.Rules[0].TTL != 2*time.Hour+30*time.Minute {
		t.Fatalf("新包里应是新的剩余时间：%v", b.Rules[0].TTL)
	}

	e.mustExec(t, ctx, `DELETE FROM node_defense_signing_key`)
	other := cloneForTest(svc)
	other.UseDefenseSealer(svc.sealer)
	res, err = other.PublishDefenseRules(ctx)
	if err != nil || !res.Changed || res.Seq != 3 {
		t.Fatalf("签名密钥换了应重新签发：%+v %v", res, err)
	}
	currentBundle(t, other, ctx) // 里面会用库里的新公钥验签
}

// 内容真变了（提交之后）才推进配置纪元，让在线节点收到；没变不推进。
func TestPublishBumpsConfigEpochPG(t *testing.T) {
	env, ctx := newDefenseEnvCommitted(t)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM node_defense_rules`, `DELETE FROM node_defense_bundle`, `DELETE FROM node_defense_signing_key`} {
			if err := env.exec(context.Background(), q); err != nil {
				t.Errorf("还原规则表: %v", err)
			}
		}
	})
	svc := env.svc
	now := svc.now().UTC().Truncate(time.Microsecond)
	if _, ok, err := svc.repo.InsertDefenseRule(ctx, repo.DefenseRuleRow{Prefix: "203.0.113.9/32", Level: 4, Reason: RuleReasonManual, Origin: RuleOriginManual,
		Status: RuleStatusActive, Evidence: "[]", Strikes: 1, TTLSeconds: 3600, CreatedAt: now, ExpiresAt: now.Add(time.Hour), ActivatedAt: &now}); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	before := env.nodes.configBumps.Load()
	res, err := svc.PublishDefenseRules(ctx)
	if err != nil || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if got := env.nodes.configBumps.Load(); got != before+1 {
		t.Fatalf("签发新包应推进一次配置纪元：%d→%d", before, got)
	}
	if res, err := svc.PublishDefenseRules(ctx); err != nil || res.Changed {
		t.Fatalf("没变不该重发：%+v %v", res, err)
	}
	if got := env.nodes.configBumps.Load(); got != before+1 {
		t.Fatalf("没变不该推进纪元：%d", got)
	}
}

// 列表只含在途的和最近 7 天撤销、到期的；还没被清扫但已过期的，列表上按「已到期」显示。撤销写审计。
func TestListDefenseRulesWindowAndLazyExpiryPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	mk := func(ip string, ttl time.Duration) int64 {
		r, err := svc.CreateDefenseRule(ctx, DefenseRuleInput{Prefix: ip, Level: 4, TTL: ttl, Note: "测试"})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	old, recent, live, lazy := mk("203.0.113.9", 12*time.Hour), mk("203.0.113.10", 12*time.Hour), mk("203.0.113.11", 12*time.Hour), mk("203.0.113.12", time.Hour)
	for _, id := range []int64{old, recent} {
		if err := svc.RevokeDefenseRule(ctx, id, "清理"); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ?`, ActionDefenseRuleRevoke); n != 2 {
		t.Fatalf("每次撤销写 1 条审计：%d", n)
	}
	clockAt(svc, svc.now().Add(2*time.Hour))
	now := svc.now()
	e.mustExec(t, ctx, `UPDATE node_defense_rules SET revoked_at = ?::timestamptz - interval '8 days' WHERE id = ?`, now, old)
	e.mustExec(t, ctx, `UPDATE node_defense_rules SET revoked_at = ?::timestamptz - interval '6 days' WHERE id = ?`, now, recent)
	list, err := svc.ListDefenseRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	status := map[int64]string{}
	for _, r := range list {
		status[r.ID] = r.Status
	}
	if _, ok := status[old]; ok {
		t.Fatal("撤销超过 7 天的不该出现在列表里")
	}
	if status[recent] != RuleStatusRevoked || status[live] != RuleStatusActive || status[lazy] != RuleStatusExpired {
		t.Fatalf("状态不对：%v", status)
	}
}

// 决策只看最近 24 小时的事件：20 小时前的算，30 小时前的不算。
func TestDecideWindowPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	seedAt := func(src string, hoursAgo int) {
		e.mustExec(t, ctx, `
			INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
			SELECT date_trunc('hour', ?::timestamptz) - make_interval(hours => ?::int) - (h || ' hours')::interval, ?, ?::inet, sc, 100, 2
			  FROM generate_series(0, 2) h, unnest(ARRAY[1, 6, 8, 9]) sc ON CONFLICT DO NOTHING`, svc.now(), hoursAgo, srv, src)
	}
	seedAt("203.0.113.20", 20)
	seedAt("203.0.113.30", 30)
	res, err := svc.DecideDefense(ctx)
	if err != nil || res.Candidates != 1 || res.Blocked != 1 {
		t.Fatalf("只有 20 小时前的那个算候选：%+v %v", res, err)
	}
	var p string
	if err := e.row(ctx, `SELECT prefix::text FROM node_defense_rules WHERE origin = 'auto'`).Scan(&p); err != nil || p != "203.0.113.20/32" {
		t.Fatalf("%q %v", p, err)
	}
}

// 一轮封不完时，先封分数高的。
func TestDecideBlocksHighestScoresFirstPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	seed := func(prefix string, n int, scenarios string) {
		e.mustExec(t, ctx, `
			INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level)
			SELECT date_trunc('hour', ?::timestamptz) - (h || ' hours')::interval, ?, (? || (i + 1))::inet, sc, 100, 2
			  FROM generate_series(0, ?) i, generate_series(0, 2) h, unnest(`+scenarios+`) sc`, svc.now(), srv, prefix, n-1)
	}
	seed("203.0.10.", decideMaxNew, "ARRAY[1, 6, 8, 9]") // 90 分
	seed("203.1.10.", 10, "ARRAY[1, 6, 9]")              // 80 分，同样是 severe，但更低
	res, err := svc.DecideDefense(ctx)
	if err != nil || res.Candidates != decideMaxNew+10 || res.Blocked != decideMaxNew || res.Capped != 10 {
		t.Fatalf("%+v %v", res, err)
	}
	if n := autoRuleCount(t, e, ctx, `host(prefix) LIKE '203.0.10.%'`); n != decideMaxNew {
		t.Fatalf("名额应全给分数高的：%d", n)
	}
	if n := autoRuleCount(t, e, ctx, `host(prefix) LIKE '203.1.10.%'`); n != 0 {
		t.Fatalf("分数低的不该挤进来：%d", n)
	}
}

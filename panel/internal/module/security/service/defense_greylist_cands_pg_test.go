package service

// 灰名单前缀收集、编译与同步结果的细节测试（defense_greylist.go）：多来源合并与排序、过宽 / 内网剔除、单包上限、
// 豁免与编译输入、配置装入、CrowdSec 同步返回值、规则包去重不丢更新。名单内容直接注入内存，不走网络。

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/crowdsec"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/nodeapi/defrules"
)

// inject 把一份名单的数据直接交给节点侧端口（name 是带 grey_ 前缀的全名）。
func (e *greyEnv) inject(name string, prefixes ...string) {
	ps := make([]netip.Prefix, len(prefixes))
	for i, p := range prefixes {
		ps[i] = netip.MustParsePrefix(p)
	}
	e.nodes.setGreySet(name, ipintel.NewPrefixSet(ps))
}

func greySrc(name string, level uint8) GreyList {
	return GreyList{Name: "grey_" + name, Short: name, Grey: level}
}

func candMap(cs []greyCand) map[string]greyCand {
	m := map[string]greyCand{}
	for _, c := range cs {
		m[c.prefix.String()] = c
	}
	return m
}

// 多个来源：同前缀留较高级别（平手留先到的），公开名单与 CrowdSec 合并；内网 / 非全局 / 过宽的丢掉；非灰名单的名单不参与；
// 没数据的名单给提示；结果按（地址，前缀长度）排序。
func TestGreyCandidatesMergeFilterAndOrderPG(t *testing.T) {
	e := newGreyEnv(t)
	e.nodes.setGreyLists(greySrc("a", 2), greySrc("b", 3), greySrc("c", 0), greySrc("d", 2), greySrc("e", 2))
	e.inject("grey_a", "198.51.100.0/24", "203.0.113.0/24", "130.1.0.0/16", "2a00:1450::/32",
		"8.0.0.0/8", "10.1.0.0/16", "fd00:1234::/32", "127.5.0.0/16", "224.1.0.0/16", "169.254.0.0/16")
	e.inject("grey_b", "203.0.113.0/24", "203.0.0.0/24", "130.2.0.0/15", "2a00:1450::/31")
	e.inject("grey_c", "45.45.0.0/16")
	e.inject("grey_e", "203.0.0.0/16")
	e.svc.grey.store.Apply(crowdsec.Stream{New: []crowdsec.Decision{
		{Scope: "Ip", Value: "198.51.100.5", Type: "ban", Scenario: "x/ssh-bf", Duration: "3h"},
		{Scope: "Range", Value: "203.0.113.0/24", Type: "ban", Scenario: "x/y", Duration: "3h"},
		{Scope: "Range", Value: "198.51.100.0/24", Type: "ban", Scenario: "x/portscan", Duration: "3h"},
	}}, true, e.svc.now())

	got, notes := e.svc.greyCandidates(e.ctx, e.svc.now())
	var order []string
	for _, c := range got {
		order = append(order, c.prefix.String())
	}
	wantOrder := "130.1.0.0/16 198.51.100.0/24 198.51.100.5/32 203.0.0.0/16 203.0.0.0/24 203.0.113.0/24 2a00:1450::/32"
	if strings.Join(order, " ") != wantOrder {
		t.Fatalf("顺序或集合不对：\n得 %s\n要 %s", strings.Join(order, " "), wantOrder)
	}
	m := candMap(got)
	for p, w := range map[string]struct {
		level  uint8
		reason uint16
	}{
		"130.1.0.0/16":    {2, RuleReasonGreyList},
		"198.51.100.0/24": {3, RuleReasonGreyBouncer}, // 名单给 L2，CrowdSec 的扫描场景给 L3：高的赢
		"198.51.100.5/32": {2, RuleReasonGreyBouncer},
		"203.0.0.0/16":    {2, RuleReasonGreyList},
		"203.0.0.0/24":    {3, RuleReasonGreyList},
		"203.0.113.0/24":  {3, RuleReasonGreyList}, // a 给 L2、b 给 L3；CrowdSec 给 L2：L3 赢
		"2a00:1450::/32":  {2, RuleReasonGreyList},
	} {
		if c := m[p]; c.level != w.level || c.reason != w.reason {
			t.Errorf("%s：期望 L%d 原因 %d，得 L%d 原因 %d", p, w.level, w.reason, c.level, c.reason)
		}
	}
	joined := strings.Join(notes, "|")
	if !strings.Contains(joined, "灰名单名单 d 还没有可用数据") {
		t.Errorf("没数据的名单应提示：%v", notes)
	}
	if !strings.Contains(joined, "有 3 条前缀比 IPv4 /16、IPv6 /32 更宽") {
		t.Errorf("过宽的有 3 条（8.0.0.0/8、130.2.0.0/15、2a00:1450::/31），内网 / 保留地址静默忽略：%v", notes)
	}
	if strings.Contains(joined, "截断") {
		t.Errorf("没超上限不该提示截断：%v", notes)
	}
}

func genPrefixes(first int, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%d.%d.%d.0/24", first, i>>7, (i&127)*2) // 第三段隔一个放一个，互不相邻
	}
	return out
}

// 超过单包上限：同级别按名单配置顺序截断（先列的名单留下，后列的名单里靠前的地址留下）。
func TestGreyCandidatesCapKeepsEarlierListsPG(t *testing.T) {
	e := newGreyEnv(t)
	e.nodes.setGreyLists(greySrc("first", 2), greySrc("second", 2))
	e.inject("grey_first", genPrefixes(12, 20000)...)
	e.inject("grey_second", genPrefixes(11, 20000)...)
	got, notes := e.svc.greyCandidates(e.ctx, e.svc.now())
	if len(got) != greyMaxRules {
		t.Fatalf("应截断到 %d，得 %d", greyMaxRules, len(got))
	}
	first, second := 0, map[string]bool{}
	for _, c := range got {
		switch c.prefix.Addr().As4()[0] {
		case 12:
			first++
		case 11:
			second[c.prefix.String()] = true
		}
	}
	if first != 20000 || len(second) != 10000 {
		t.Fatalf("先列的名单应全留（%d），后列的留 10000（%d）", first, len(second))
	}
	for _, p := range genPrefixes(11, 10000) {
		if !second[p] {
			t.Fatalf("后列名单里靠前的地址应留下：缺 %s", p)
		}
	}
	if !strings.Contains(strings.Join(notes, "|"), fmt.Sprintf("灰名单共 40000 条，超过单包上限 %d", greyMaxRules)) {
		t.Fatalf("应提示截断：%v", notes)
	}
	for i := 1; i < len(got); i++ {
		if !got[i-1].prefix.Addr().Less(got[i].prefix.Addr()) {
			t.Fatalf("截断后应按地址排序：%s 在 %s 前", got[i-1].prefix, got[i].prefix)
		}
	}
}

// 恰好等于上限：不截断、不提示；多一条就提示。
func TestGreyCandidatesExactlyAtCapPG(t *testing.T) {
	e := newGreyEnv(t)
	e.nodes.setGreyLists(greySrc("one", 2))
	e.inject("grey_one", genPrefixes(12, greyMaxRules)...)
	got, notes := e.svc.greyCandidates(e.ctx, e.svc.now())
	if len(got) != greyMaxRules || strings.Contains(strings.Join(notes, "|"), "截断") {
		t.Fatalf("恰好 %d 条不该截断：%d %v", greyMaxRules, len(got), notes)
	}
	e.inject("grey_one", genPrefixes(12, greyMaxRules+1)...)
	got, notes = e.svc.greyCandidates(e.ctx, e.svc.now())
	if len(got) != greyMaxRules || !strings.Contains(strings.Join(notes, "|"), "截断") {
		t.Fatalf("多一条应截断并提示：%d %v", len(got), notes)
	}
}

// 前缀下限的边界：IPv4 /16、IPv6 /32 本身保留，再宽一位丢掉。
func TestGreyCandidatesPrefixFloorsPG(t *testing.T) {
	e := newGreyEnv(t)
	e.nodes.setGreyLists(greySrc("a", 2), greySrc("b", 2))
	e.inject("grey_a", "130.1.0.0/16", "2a00:1450::/32")
	e.inject("grey_b", "130.2.0.0/15", "2a00:1450::/31")
	got, notes := e.svc.greyCandidates(e.ctx, e.svc.now())
	m := candMap(got)
	if len(m) != 2 || m["130.1.0.0/16"].level == 0 || m["2a00:1450::/32"].level == 0 {
		t.Fatalf("得 %v", m)
	}
	if !strings.Contains(strings.Join(notes, "|"), "有 2 条前缀") {
		t.Fatalf("%v", notes)
	}
}

func greyRulesOf(out compiledBundle) []defrules.Rule {
	var rs []defrules.Rule
	for _, r := range out.rules {
		if r.Op == defrules.Grey {
			rs = append(rs, r)
		}
	}
	return rs
}

// 编译：关着或没候选就什么都不产出；读豁免失败整次放弃；与豁免重叠的整条剔掉并计数；规则字段与计数正确。
func TestCompileGreyDirectPG(t *testing.T) {
	e := newGreyEnv(t)
	cands := []greyCand{
		{netip.MustParsePrefix("198.51.100.0/24"), 3, RuleReasonGreyList},
		{netip.MustParsePrefix("198.51.102.0/24"), 2, RuleReasonGreyBouncer},
		{netip.MustParsePrefix("198.51.104.0/24"), 2, RuleReasonGreyBouncer},
	}
	var out compiledBundle
	if err := e.svc.compileGrey(e.ctx, compileInputs{greyMode: DefenseModeOff, grey: cands}, &out); err != nil || len(out.rules) != 0 || out.grey != 0 || len(out.notes) != 0 {
		t.Fatalf("off 时不该产出：%+v %v", out, err)
	}
	out = compiledBundle{}
	if err := e.svc.compileGrey(e.ctx, compileInputs{greyMode: DefenseModeMonitor}, &out); err != nil || len(out.rules) != 0 || len(out.notes) != 0 {
		t.Fatalf("没候选时不该产出也不该写摘要：%+v %v", out, err)
	}

	canceled, cancel := context.WithCancel(e.ctx)
	cancel()
	out = compiledBundle{}
	if err := e.svc.compileGrey(canceled, compileInputs{greyMode: DefenseModeEnforce, grey: cands}, &out); err == nil || len(out.rules) != 0 {
		t.Fatalf("读豁免失败应放弃本次编译：%+v %v", out, err)
	}

	if _, err := e.svc.CreateExemption(e.ctx, DefenseExemptionInput{Prefix: "198.51.102.0/24", Note: "自家"}); err != nil {
		t.Fatal(err)
	}
	out = compiledBundle{}
	if err := e.svc.compileGrey(e.ctx, compileInputs{greyMode: DefenseModeEnforce, grey: cands}, &out); err != nil {
		t.Fatal(err)
	}
	rs := greyRulesOf(out)
	if len(rs) != 2 || out.grey != 2 || out.skipped != 1 {
		t.Fatalf("应出 2 条、剔掉 1 条：%d 条 grey=%d skipped=%d", len(rs), out.grey, out.skipped)
	}
	if rs[0].Prefix.String() != "198.51.100.0/24" || rs[0].Level != 3 || rs[0].Reason != RuleReasonGreyList || rs[0].ID != greyRuleIDBase+1 || rs[0].TTL != greyRuleTTL {
		t.Fatalf("第一条：%+v", rs[0])
	}
	if rs[1].Prefix.String() != "198.51.104.0/24" || rs[1].ID != greyRuleIDBase+2 {
		t.Fatalf("第二条（豁免的那条被剔掉后 id 连续）：%+v", rs[1])
	}
	if n := strings.Join(out.notes, "|"); !strings.Contains(n, "与豁免重叠") || !strings.Contains(n, "灰名单策略 enforce：下发 2 条") {
		t.Fatalf("摘要：%v", out.notes)
	}

	out = compiledBundle{}
	if err := e.svc.compileGrey(e.ctx, compileInputs{greyMode: DefenseModeMonitor, grey: cands[:1]}, &out); err != nil {
		t.Fatal(err)
	}
	if rs := greyRulesOf(out); len(rs) != 1 || rs[0].Reason != RuleReasonGreyList|defrules.ReasonObserve {
		t.Fatalf("monitor 应带只观察位：%+v", rs)
	}
}

// UseGreylist 让 CrowdSec 下一次同步重新拿全量；不合法的配置不动现有设置。（公开名单装成 node 的名单来源在 node 测。）
func TestUseGreylistBuildsSourcesPG(t *testing.T) {
	e := newGreyEnv(t)
	cfg := GreylistConfig{
		Lists:       []GreylistList{{Name: "scanners", URL: "https://lists.example.com/s.txt", Level: 3}, {Name: "abuse", URL: "https://lists.example.com/a.txt", Level: 2}},
		CrowdSecURL: e.lapi.URL, CrowdSecKey: "bouncer-key-xyz",
	}
	e.svc.grey.mu.Lock()
	e.svc.grey.started = true
	e.svc.grey.mu.Unlock()
	if err := e.svc.UseGreylist(cfg, e.lapi.Client()); err != nil {
		t.Fatal(err)
	}
	if e.svc.grey.started {
		t.Fatal("重装配置后应重新拿全量")
	}
	// 不合法的配置不动现有设置
	bad := cfg
	bad.Lists = []GreylistList{{Name: "Bad", URL: "https://x.example.com/l", Level: 2}}
	if err := e.svc.UseGreylist(bad, nil); err == nil || e.svc.grey.client == nil {
		t.Fatalf("不合法配置应拒绝且不改动：%v", err)
	}
	// 去掉 CrowdSec：不再同步
	cfg.CrowdSecURL, cfg.CrowdSecKey = "", ""
	if err := e.svc.UseGreylist(cfg, nil); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.svc.GreylistStatus(e.ctx); st.CrowdSecConfigured {
		t.Fatal("去掉配置后不该再显示已配置")
	}
}

// 校验的边界：名单数、地址长度。
func TestGreylistConfigBoundsPG(t *testing.T) {
	lists := func(n int) []GreylistList {
		var ls []GreylistList
		for i := 0; i < n; i++ {
			ls = append(ls, GreylistList{Name: fmt.Sprintf("l%d", i), URL: "https://x.example.com/l", Level: 2})
		}
		return ls
	}
	if err := (GreylistConfig{Lists: lists(greyMaxLists)}).Validate(); err != nil {
		t.Fatalf("%d 个名单合法：%v", greyMaxLists, err)
	}
	if err := (GreylistConfig{Lists: lists(greyMaxLists + 1)}).Validate(); err == nil {
		t.Fatal("名单太多应拒绝")
	}
	url := func(n int) string {
		return "https://x.example.com/" + strings.Repeat("a", n-len("https://x.example.com/"))
	}
	if err := (GreylistConfig{Lists: []GreylistList{{Name: "x", URL: url(512), Level: 2}}}).Validate(); err != nil {
		t.Fatalf("512 字节的地址合法：%v", err)
	}
	if err := (GreylistConfig{Lists: []GreylistList{{Name: "x", URL: url(513), Level: 2}}}).Validate(); err == nil {
		t.Fatal("513 字节的地址应拒绝")
	}
}

// 同步结果：只有删除的增量也算有变化；全量即使内容没变也算；没变化的增量不算。
func TestSyncCrowdSecChangedFlagPG(t *testing.T) {
	e := newGreyEnv(t)
	clockAt(e.svc, time.Now().UTC().Truncate(time.Second))
	e.lapiBody.Store(`{"new":null,"deleted":null}`)
	if changed, err := e.svc.SyncCrowdSec(e.ctx); err != nil || !changed {
		t.Fatalf("全量（哪怕是空的）算有变化：%v %v", changed, err)
	}
	e.lapiNew(lapiDec("Ip", "192.0.2.77", "ban", "x/ssh-bf", "3h"))
	if changed, err := e.svc.SyncCrowdSec(e.ctx); err != nil || !changed {
		t.Fatalf("增量新增：%v %v", changed, err)
	}
	e.lapiBody.Store(`{"new":null,"deleted":[` + lapiDec("Ip", "192.0.2.77", "ban", "x/ssh-bf", "") + `]}`)
	if changed, err := e.svc.SyncCrowdSec(e.ctx); err != nil || !changed {
		t.Fatalf("增量只有删除也算有变化：%v %v", changed, err)
	}
	e.lapiBody.Store(`{"new":null,"deleted":[` + lapiDec("Ip", "192.0.2.99", "ban", "x/ssh-bf", "") + `]}`)
	if changed, err := e.svc.SyncCrowdSec(e.ctx); err != nil || changed {
		t.Fatalf("删除不存在的条目不算变化：%v %v", changed, err)
	}
}

// 规则包去重不能丢更新：名单级别变了、monitor 切 enforce，包都要重出。
func TestGreylistPublishNotStalePG(t *testing.T) {
	e := newGreyEnv(t)
	e.nodes.setGreyLists(greySrc("a", 3))
	e.inject("grey_a", "198.51.100.0/24", "198.51.102.0/24")
	e.setPolicy(t, DefenseModeMonitor)
	b := e.bundle(t)
	if gr := greyRules(b); len(gr) != 2 || gr[0].Reason&defrules.ReasonObserve == 0 || gr[0].Level != 3 {
		t.Fatalf("monitor：%+v", gr)
	}
	e.setPolicy(t, DefenseModeEnforce)
	b = e.bundle(t)
	if gr := greyRules(b); len(gr) != 2 || gr[0].Reason&defrules.ReasonObserve != 0 || gr[0].Level != 3 {
		t.Fatalf("monitor 切 enforce 后应去掉只观察位：%+v", gr)
	}
	// 同样的前缀、级别变了（配置改了名单的级别）
	e.nodes.setGreyLists(greySrc("a", 2))
	r, err := e.svc.PublishDefenseRules(e.ctx)
	if err != nil || !r.Changed {
		t.Fatalf("级别变了应出新包：%+v %v", r, err)
	}
	if gr := greyRules(e.bundle(t)); len(gr) != 2 || gr[0].Level != 2 {
		t.Fatalf("新包里应是 L2：%+v", gr)
	}
	// 原因变了（同一前缀从公开名单变成 CrowdSec 给出的同级别）也算内容变化
	e.nodes.setGreyLists()
	e.svc.grey.store.Apply(crowdsec.Stream{New: []crowdsec.Decision{
		{Scope: "Range", Value: "198.51.100.0/24", Type: "ban", Scenario: "x/y", Duration: "3h"},
		{Scope: "Range", Value: "198.51.102.0/24", Type: "ban", Scenario: "x/y", Duration: "3h"},
	}}, true, e.svc.now())
	r, err = e.svc.PublishDefenseRules(e.ctx)
	if err != nil || !r.Changed {
		t.Fatalf("来源变了应出新包：%+v %v", r, err)
	}
	if gr := greyRules(e.bundle(t)); len(gr) != 2 || gr[0].Reason != RuleReasonGreyBouncer {
		t.Fatalf("新包里原因应是 CrowdSec：%+v", gr)
	}
}

// 状态页只列灰名单名单，不混进别的名单。
func TestGreylistStatusListsOnlyGreyPG(t *testing.T) {
	e := newGreyEnv(t)
	e.refreshList(t)
	all, err := e.nodes.DefenseListStatus(e.ctx)
	if err != nil || len(all) < 2 {
		t.Fatalf("前提：应有两个名单：%+v %v", all, err)
	}
	st, err := e.svc.GreylistStatus(e.ctx)
	if err != nil || len(st.Lists) != 1 || st.Lists[0].Name != "grey_scanners" {
		t.Fatalf("状态里只该有灰名单：%+v %v", st.Lists, err)
	}
}

// 节点上报的灰名单计数落库，并随规则页的节点列表读出；后一份上报整行覆盖前一份。
func TestGreyCountersRoundTripPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := svc.now()
	report := func(seq uint64, applied, would uint64) DefenseReport {
		return DefenseReport{
			BootID: "boot-g", BatchSeq: seq, WindowStart: now.Add(-time.Minute), WindowEnd: now,
			Stats: DefenseStats{Mode: "monitor", GreyApplied: applied, WouldGrey: would},
		}
	}
	for i, c := range [][2]uint64{{3, 9}, {5, 12}} {
		if err := svc.IngestDefense(ctx, server, report(uint64(i+1), c[0], c[1])); err != nil {
			t.Fatal(err)
		}
	}
	v, err := svc.DefenseRulesOverview(ctx)
	if err != nil || len(v.Nodes) != 1 {
		t.Fatalf("%+v %v", v.Nodes, err)
	}
	if n := v.Nodes[0]; n.GreyApplied != 5 || n.WouldGrey != 12 {
		t.Fatalf("应是最后一份的计数：%+v", n)
	}
	if v.Greylist.Policy.Mode != DefenseModeOff {
		t.Fatalf("规则页应带灰名单策略（缺省 off）：%+v", v.Greylist)
	}
	// 超出 int64 的值夹到上限，不写坏库
	if err := svc.IngestDefense(ctx, server, report(3, ^uint64(0), ^uint64(0))); err != nil {
		t.Fatal(err)
	}
	if v, err = svc.DefenseRulesOverview(ctx); err != nil || v.Nodes[0].GreyApplied <= 0 || v.Nodes[0].WouldGrey <= 0 {
		t.Fatalf("超大值应被夹住而不是变负：%+v %v", v.Nodes, err)
	}
}

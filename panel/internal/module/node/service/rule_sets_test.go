package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeGeoSets 是 GeoIPSets 的桩：按国家给网段，ready、err 可改。
type fakeGeoSets struct {
	sets    map[string][]netip.Prefix
	version int64
	ready   bool
	err     error
	asked   []string
}

func (f *fakeGeoSets) CountryPrefixes(code string) ([]netip.Prefix, int64, bool, error) {
	f.asked = append(f.asked, code)
	if f.err != nil {
		return nil, 0, false, f.err
	}
	if !f.ready {
		return nil, 0, false, nil
	}
	return f.sets[code], f.version, true, nil
}

func (f *fakeGeoSets) OnReady(func()) {}

func docWithRoutes(t *testing.T, nodeID uuid.UUID, routes ...map[string]any) NodeConfigDoc {
	t.Helper()
	body, err := json.Marshal(map[string]any{"server_port": 443, "protocol": "vless", "routes": routes, "final": "direct"})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return NodeConfigDoc{NodeID: nodeID, NodeType: "vless", JSON: body, SHA256: hex.EncodeToString(sum[:])}
}

func fixedResolver(sets map[string]RuleSetData) ruleSetResolver {
	return func(kind, value string) (RuleSetData, error) {
		d, ok := sets[kind+"-"+value]
		if !ok {
			return RuleSetData{}, fmt.Errorf("没有 %s-%s", kind, value)
		}
		return d, nil
	}
}

// 改写：geoip / geosite 换成 rule_set（名字「条件-值」、值小写去重），其余条件原样；rule_sets 按名字记摘要，
// 内容列表按摘要去重排序；摘要按新 JSON 重算。没有这两类条件的文档逐字节不变（旧节点与没用的节点摘要不动）。
func TestWithRuleSetsRewrites(t *testing.T) {
	cn, _ := encodeRuleSet("cn", ipRuleSet{IPCIDR: []string{"198.51.100.0/24"}})
	google, _ := encodeRuleSet("google", domainRuleSet{DomainSuffix: []string{"example.com"}})
	resolve := fixedResolver(map[string]RuleSetData{"geoip-cn": cn, "geosite-google": google, "geosite-google@ads": google})

	plain := docWithRoutes(t, nodeA, map[string]any{"outbound": "block", "matcher": map[string]any{"domain": []string{"geoip.example"}}})
	got, err := withRuleSets(plain, func() bool { return true }, resolve)
	if err != nil || string(got.JSON) != string(plain.JSON) || got.SHA256 != plain.SHA256 || got.RuleSets != nil {
		t.Fatalf("没有 geoip / geosite 条件的文档应原样：%v %s", err, got.JSON)
	}

	doc := docWithRoutes(t, nodeA,
		map[string]any{"outbound": "block", "matcher": map[string]any{"geoip": []string{"CN", "cn"}, "port": []int{443}}},
		map[string]any{"outbound": "direct", "matcher": map[string]any{"geosite": []string{"google", "Google@ADS"}}},
	)
	got, err = withRuleSets(doc, func() bool { return true }, resolve)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Routes []struct {
			Matcher map[string]any `json:"matcher"`
		} `json:"routes"`
		RuleSets map[string]string `json:"rule_sets"`
	}
	if err := json.Unmarshal(got.JSON, &m); err != nil {
		t.Fatal(err)
	}
	if r0 := m.Routes[0].Matcher; fmt.Sprint(r0["rule_set"]) != "[geoip-cn]" || r0["geoip"] != nil || fmt.Sprint(r0["port"]) != "[443]" {
		t.Errorf("第一条：%v", r0)
	}
	if r1 := m.Routes[1].Matcher; fmt.Sprint(r1["rule_set"]) != "[geosite-google geosite-google@ads]" || r1["geosite"] != nil {
		t.Errorf("第二条：%v", r1)
	}
	want := map[string]string{"geoip-cn": cn.SHA256, "geosite-google": google.SHA256, "geosite-google@ads": google.SHA256}
	if fmt.Sprint(m.RuleSets) != fmt.Sprint(want) {
		t.Errorf("rule_sets = %v，要 %v", m.RuleSets, want)
	}
	sum := sha256.Sum256(got.JSON)
	if got.SHA256 != hex.EncodeToString(sum[:]) || got.SHA256 == doc.SHA256 {
		t.Errorf("摘要没按新 JSON 重算")
	}
	wantList := []RuleSetData{cn, google}
	slices.SortFunc(wantList, func(a, b RuleSetData) int { return strings.Compare(a.SHA256, b.SHA256) })
	if len(got.RuleSets) != 2 || got.RuleSets[0].SHA256 != wantList[0].SHA256 || got.RuleSets[1].SHA256 != wantList[1].SHA256 {
		t.Errorf("内容列表应按摘要去重排序：%v", got.RuleSets)
	}
}

// 入口注入的路由组规则（chain_route.go）先改写好、带着 rule_sets 与内容；入口自己的规则再改写时并进去，不覆盖。
func TestWithRuleSetsKeepsInjected(t *testing.T) {
	cn, _ := encodeRuleSet("cn", ipRuleSet{IPCIDR: []string{"198.51.100.0/24"}})
	us, _ := encodeRuleSet("us", ipRuleSet{IPCIDR: []string{"203.0.113.0/24"}})
	body, _ := json.Marshal(map[string]any{
		"server_port": 443, "protocol": "vless", "final": "direct",
		"routes": []any{
			map[string]any{"outbound": "cr-nf", "matcher": map[string]any{"rule_set": []string{"geoip-us"}, "chain_code": []int{1}}},
			map[string]any{"outbound": "block", "matcher": map[string]any{"geoip": []string{"cn"}}},
		},
		"rule_sets": map[string]string{"geoip-us": us.SHA256},
	})
	doc := NodeConfigDoc{NodeID: nodeA, NodeType: "vless", JSON: body, RuleSets: []RuleSetData{us}}
	got, err := withRuleSets(doc, func() bool { return true }, fixedResolver(map[string]RuleSetData{"geoip-cn": cn}))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		RuleSets map[string]string `json:"rule_sets"`
	}
	if err := json.Unmarshal(got.JSON, &m); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"geoip-cn": cn.SHA256, "geoip-us": us.SHA256}; fmt.Sprint(m.RuleSets) != fmt.Sprint(want) {
		t.Errorf("rule_sets = %v，要 %v", m.RuleSets, want)
	}
	if len(got.RuleSets) != 2 || !slices.ContainsFunc(got.RuleSets, func(d RuleSetData) bool { return d.SHA256 == us.SHA256 }) {
		t.Errorf("注入的规则集内容丢了：%v", got.RuleSets)
	}
}

// 国家网段：private 固定；还在算的暂缓（errRuleSetPending）；算失败的跳过不暂缓（免得整台一直卡住）；没有城市库跳过；
// 超过单份上限跳过；同一库版本只编码一次，库换了重编。
func TestGeoIPRuleSet(t *testing.T) {
	s := &Service{}
	if _, err := s.geoIPRuleSet("cn"); err == nil || errors.Is(err, errRuleSetPending) {
		t.Fatalf("没有城市库应跳过而不是暂缓：%v", err)
	}
	priv, err := s.geoIPRuleSet(geoIPPrivate)
	if err != nil || !strings.Contains(string(priv.Content), `"10.0.0.0/8"`) {
		t.Fatalf("private：%v %s", err, priv.Content)
	}

	g := &fakeGeoSets{}
	s.geoSets = g
	if _, err := s.geoIPRuleSet("cn"); !errors.Is(err, errRuleSetPending) {
		t.Fatalf("还在算应暂缓：%v", err)
	}
	g.err = errors.New("库坏了")
	if _, err := s.geoIPRuleSet("cn"); err == nil || errors.Is(err, errRuleSetPending) {
		t.Fatalf("算失败应跳过、不暂缓：%v", err)
	}
	g.err, g.ready, g.version = nil, true, 1
	g.sets = map[string][]netip.Prefix{"cn": {netip.MustParsePrefix("198.51.100.0/24")}, "jp": nil}
	a, err := s.geoIPRuleSet("cn")
	if err != nil || string(a.Content) != `{"ip_cidr":["198.51.100.0/24"]}` {
		t.Fatalf("cn：%v %s", err, a.Content)
	}
	if _, err := s.geoIPRuleSet("jp"); err == nil {
		t.Fatal("没有网段的国家应跳过")
	}
	g.sets["cn"] = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	if b, _ := s.geoIPRuleSet("cn"); b.SHA256 != a.SHA256 {
		t.Fatal("同一库版本应命中缓存")
	}
	g.version = 2
	if b, _ := s.geoIPRuleSet("cn"); b.SHA256 == a.SHA256 {
		t.Fatal("库换了应重编")
	}

	// 上限：网段多到编码后超过单份上限（每条 /32 编码后至少 12 字节）
	var many []netip.Prefix
	for i := 0; len(many) < maxRuleSetBytes/12+1; i++ {
		many = append(many, netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 32))
	}
	g.sets["us"], g.version = many, 3
	if _, err := s.geoIPRuleSet("us"); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("超过上限应拒：%v", err)
	}
}

func TestEncodeRuleSetLimit(t *testing.T) {
	// 内容正好 maxRuleSetBytes 字节收，多一个字节拒
	pad := strings.Repeat("a", maxRuleSetBytes-len(`{"domain":[""]}`))
	if d, err := encodeRuleSet("x", domainRuleSet{Domain: []string{pad}}); err != nil || len(d.Content) != maxRuleSetBytes {
		t.Fatalf("正好上限应收：%v %d", err, len(d.Content))
	}
	if _, err := encodeRuleSet("x", domainRuleSet{Domain: []string{pad + "a"}}); err == nil {
		t.Fatal("超过上限一个字节应拒")
	}
}

func ruleSetDoc(t *testing.T, nodeID uuid.UUID, tag byte, sets ...RuleSetData) NodeConfigDoc {
	t.Helper()
	d := mkDoc(nodeID, tag)
	d.RuleSets = sets
	return d
}

// 会话：只给协商了 rule_sets_v1 的会话补发规则集；Hello 报过的、已发出的不再发；配置在规则集之后；
// 节点回执 rule_set_missing 时把这个节点引用的当成没有、补发；暂缓的节点沿用上一份完整文档，别的节点照常增删改。
func TestSessionRuleSets(t *testing.T) {
	ctx := context.Background()
	rsA := RuleSetData{SHA256: strings.Repeat("1", 64), Content: []byte(`{"ip_cidr":["198.51.100.0/24"]}`)}
	rsB := RuleSetData{SHA256: strings.Repeat("2", 64), Content: []byte(`{"domain":["example.com"]}`)}

	b := newFakeBackend()
	_, s := openRosterSession(t, b, Hello{Features: []string{FeatureRuleSets}, RuleSetSHA256: []string{rsB.SHA256}})
	_ = pending(s)

	s.applyConfig(100, []NodeConfigDoc{ruleSetDoc(t, nodeA, 'a', rsA, rsB), ruleSetDoc(t, nodeB, 'b', rsA)})
	msgs := pending(s)
	if len(msgs) != 1 || msgs[0].Kind != OutConfig {
		t.Fatalf("应只有一份配置：%+v", msgs)
	}
	if got := msgs[0].Config.RuleSets; len(got) != 1 || got[0].SHA256 != rsA.SHA256 {
		t.Fatalf("只补发节点没有的 rsA（rsB Hello 报过、rsA 两个节点共用只发一次）：%v", got)
	}

	// 下一份配置还引用 rsA：已发出，不再挂
	s.applyConfig(101, []NodeConfigDoc{ruleSetDoc(t, nodeA, 'c', rsA)})
	if msgs = pending(s); len(msgs) != 1 || len(msgs[0].Config.RuleSets) != 0 {
		t.Fatalf("已发过的不应再挂：%+v", msgs)
	}

	// 节点说缺：补发这个节点引用的
	s.HandleConfigAck(ctx, ConfigAck{NodeID: nodeA, SHA256: strings.Repeat("c", 64), Phase: ConfigFailed, ReasonCode: reasonRuleSetMissing})
	msgs = pending(s)
	if len(msgs) != 1 || msgs[0].Kind != OutRuleSets || len(msgs[0].RuleSets) != 1 || msgs[0].RuleSets[0].SHA256 != rsA.SHA256 {
		t.Fatalf("rule_set_missing 应补发 rsA：%+v", msgs)
	}
	// 别的失败原因不补发
	s.HandleConfigAck(ctx, ConfigAck{NodeID: nodeA, SHA256: strings.Repeat("c", 64), Phase: ConfigFailed, ReasonCode: "apply_failed"})
	if msgs = pending(s); len(msgs) != 0 {
		t.Fatalf("别的原因不应补发：%+v", msgs)
	}

	// 暂缓：只有暂缓的节点沿用上一份完整文档，别的节点照新的全量增删改（B 等待中时撤掉 A）
	docB := ruleSetDoc(t, nodeB, 'e', rsA)
	s.applyConfig(102, []NodeConfigDoc{mkDoc(nodeA, 'd'), docB})
	if msgs = pending(s); len(msgs) != 1 || msgs[0].Kind != OutConfig || len(msgs[0].Config.Nodes) != 2 {
		t.Fatalf("A+B 应照发：%+v", msgs)
	}
	s.applyConfig(103, []NodeConfigDoc{{NodeID: nodeB, Hold: true}})
	msgs = pending(s)
	if len(msgs) != 1 || msgs[0].Kind != OutConfig || len(msgs[0].Config.Nodes) != 1 || msgs[0].Config.Nodes[0].SHA256 != docB.SHA256 {
		t.Fatalf("A 已删、B 暂缓：应照发一份只有 B 上一份文档的全量：%+v", msgs)
	}
	s.mu.Lock()
	_, aSent := s.cfgSent[nodeA]
	bSent := s.cfgSent[nodeB]
	s.mu.Unlock()
	if aSent || bSent != docB.SHA256 {
		t.Fatalf("发出后 cfgSent 应只剩 B 的上一份：A 在=%v B=%s", aSent, bSent)
	}
	s.applyConfig(104, []NodeConfigDoc{{NodeID: nodeB, Hold: true}, {NodeID: nodeA, Hold: true}})
	if msgs = pending(s); len(msgs) != 0 {
		t.Fatalf("仍在暂缓、节点端没有 A 的配置：什么都不用发：%+v", msgs)
	}
	s.applyConfig(105, []NodeConfigDoc{mkDoc(nodeA, 'f'), mkDoc(nodeB, 'g')})
	if msgs = pending(s); len(msgs) != 1 || msgs[0].Kind != OutConfig || len(msgs[0].Config.Nodes) != 2 {
		t.Fatalf("暂缓解除后应照发：%+v", msgs)
	}

	// 面板重启后（本进程没有 B 的完整文档、节点端靠 Hello 报着它在跑）：重现不出那份文档，只能整台这一轮不发，不停掉 B
	_, fresh := openRosterSession(t, newFakeBackend(), Hello{Features: []string{FeatureRuleSets},
		AppliedConfigs: map[uuid.UUID]string{nodeA: mkDoc(nodeA, 'f').SHA256, nodeB: mkDoc(nodeB, 'g').SHA256}})
	_ = pending(fresh)
	fresh.applyConfig(100, []NodeConfigDoc{{NodeID: nodeB, Hold: true}})
	if msgs = pending(fresh); len(msgs) != 0 {
		t.Fatalf("重现不出暂缓节点的文档时应整台不发：%+v", msgs)
	}

	// 没协商 rule_sets_v1 的会话：不挂规则集，也不补发
	b2 := newFakeBackend()
	_, old := openRosterSession(t, b2, Hello{})
	_ = pending(old)
	old.applyConfig(100, []NodeConfigDoc{ruleSetDoc(t, nodeA, 'a', rsA)})
	if msgs = pending(old); len(msgs) != 1 || len(msgs[0].Config.RuleSets) != 0 {
		t.Fatalf("旧节点不应挂规则集：%+v", msgs)
	}
	old.HandleConfigAck(ctx, ConfigAck{NodeID: nodeA, SHA256: strings.Repeat("a", 64), Phase: ConfigFailed, ReasonCode: reasonRuleSetMissing})
	if msgs = pending(old); len(msgs) != 0 {
		t.Fatalf("旧节点不应补发：%+v", msgs)
	}
}

// 下发路径：暂缓的节点变成一条 Hold 文档（会话据此沿用它上一份），不当成配置错误记 ERROR。
func TestServerConfigsHoldDoc(t *testing.T) {
	out := map[uuid.UUID][]NodeConfigDoc{rosterServerID: {mkDoc(nodeA, 'a'), docWithRoutes(t, nodeB, map[string]any{"outbound": "block", "matcher": map[string]any{"geoip": []string{"cn"}}})}}
	skips := map[uuid.UUID]configSkip{}
	m, _ := openRosterSession(t, newFakeBackend(), Hello{Features: []string{FeatureRuleSets}})
	s := &Service{geoSets: &fakeGeoSets{}, sessions: m}
	s.applyRuleSets(context.Background(), out, skips)
	if sk := skips[nodeB]; !sk.Hold || !strings.Contains(sk.Reason, "暂缓") {
		t.Fatalf("还在算应记为暂缓：%+v", sk)
	}
	if len(out[rosterServerID]) != 1 || out[rosterServerID][0].NodeID != nodeA {
		t.Fatalf("暂缓的节点不在文档里：%+v", out)
	}
}

// 暂缓只冻住用到规则集的那个节点：B 暂缓期间，同一台服务器上 A 停用（从文档里拿掉）、改端口（文档变了）照常下发，
// B 沿用上一份；一台新服务器上 B 从没跑过配置时，别的节点的第一份配置照发，B 等数据备好再上。
func TestSessionHoldOnlyFreezesHeldNode(t *testing.T) {
	_, s := openRosterSession(t, newFakeBackend(), Hello{Features: []string{FeatureRuleSets}})
	_ = pending(s)
	docB := mkDoc(nodeB, 'b')
	s.applyConfig(100, []NodeConfigDoc{mkDoc(nodeA, 'a'), docB})
	_ = pending(s)
	sent := func(label string) map[uuid.UUID]string {
		t.Helper()
		msgs := pending(s)
		if len(msgs) != 1 || msgs[0].Kind != OutConfig {
			t.Fatalf("%s：应发一份配置：%+v", label, msgs)
		}
		got := map[uuid.UUID]string{}
		for _, d := range msgs[0].Config.Nodes {
			got[d.NodeID] = d.SHA256
		}
		return got
	}
	// A 改端口：A 换新文档，B 沿用上一份
	docA2 := mkDoc(nodeA, 'c')
	s.applyConfig(101, []NodeConfigDoc{docA2, {NodeID: nodeB, Hold: true}})
	if got := sent("A 改端口"); len(got) != 2 || got[nodeA] != docA2.SHA256 || got[nodeB] != docB.SHA256 {
		t.Fatalf("A 改端口应照发、B 沿用：%v", got)
	}
	// A 停用：A 从文档里拿掉，B 仍沿用上一份
	s.applyConfig(102, []NodeConfigDoc{{NodeID: nodeB, Hold: true}})
	if got := sent("A 停用"); len(got) != 1 || got[nodeB] != docB.SHA256 {
		t.Fatalf("A 停用应照发（只剩 B 的上一份）：%v", got)
	}

	// 新服务器：节点端什么都没跑；B 暂缓时 A 的第一份配置照发，B 不在里面
	_, fresh := openRosterSession(t, newFakeBackend(), Hello{Features: []string{FeatureRuleSets}})
	_ = pending(fresh)
	docA := mkDoc(nodeA, 'd')
	fresh.applyConfig(100, []NodeConfigDoc{docA, {NodeID: nodeB, Hold: true}})
	msgs := pending(fresh)
	if len(msgs) != 1 || msgs[0].Kind != OutConfig || len(msgs[0].Config.Nodes) != 1 || msgs[0].Config.Nodes[0].SHA256 != docA.SHA256 {
		t.Fatalf("新服务器上 A 的第一份配置应照发、不带 B：%+v", msgs)
	}
}

// 重连后暂缓的节点只在节点端报的摘要与缓存的那份相同时才沿用：报了别的版本（不退回旧版）或没报（不在新机器上
// 拉起没在跑的节点）都不拿缓存，前者整台这一轮不发，后者这一份里不带它。
func TestSessionHeldDocsAfterReconnect(t *testing.T) {
	cached := mkDoc(nodeB, 'b')
	for _, tc := range []struct {
		name    string
		applied map[uuid.UUID]string
		want    []string // 发出的配置里 B 的摘要；nil = 什么都不发
	}{
		{"同一版", map[uuid.UUID]string{nodeB: cached.SHA256}, []string{cached.SHA256}},
		{"另一版", map[uuid.UUID]string{nodeB: mkDoc(nodeB, 'c').SHA256}, nil},
		{"没报", nil, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newFakeBackend()
			m, s := openRosterSession(t, b, Hello{Features: []string{FeatureRuleSets}})
			_ = pending(s)
			s.applyConfig(100, []NodeConfigDoc{cached})
			_ = pending(s)
			s.Close(ErrSessionPeerGone)
			b.setConfigs(rosterServerID, []NodeConfigDoc{{NodeID: nodeB, Hold: true}, mkDoc(nodeA, 'a')})
			fresh, err := m.Open(context.Background(), rosterServerID, Hello{Features: []string{FeatureRuleSets}, AppliedConfigs: tc.applied})
			if err != nil {
				t.Fatal(err)
			}
			defer fresh.Close(ErrSessionPeerGone)
			var got []string
			sent := false
			for _, msg := range pending(fresh) {
				if msg.Kind != OutConfig {
					continue
				}
				sent = true
				got = []string{}
				for _, d := range msg.Config.Nodes {
					if d.NodeID == nodeB {
						got = append(got, d.SHA256)
					}
				}
			}
			if (tc.want == nil) != !sent || !slices.Equal(got, tc.want) {
				t.Fatalf("Hello=%v：发出=%v，B=%v，期望 B=%v", tc.applied, sent, got, tc.want)
			}
		})
	}
}

// 文档缓存不随服务器数只增不减：Tombstone（删除、退役、整台吊销）即清；全部机器断线超过 lastDocsOfflineTTL 的，
// 下一次有服务器断线时清掉，刚断线的留着等重连。
func TestSessionsLastDocsBounded(t *testing.T) {
	b := newFakeBackend()
	m := NewSessionManager(b, nil, fastOptions())
	clk := time.Now()
	m.now = func() time.Time { return clk }
	open := func() uuid.UUID {
		t.Helper()
		id := uuid.New()
		b.setConfigs(id, []NodeConfigDoc{mkDoc(nodeA, 'a')})
		s, err := m.Open(context.Background(), id, Hello{})
		if err != nil {
			t.Fatal(err)
		}
		_ = pending(s)
		s.Close(ErrSessionPeerGone)
		return id
	}
	has := func(id uuid.UUID) bool { return m.lastDocsOf(id) != nil }
	for range 12 {
		id := open()
		m.Tombstone(id, "deleted")
		if has(id) {
			t.Fatal("Tombstone 后应清掉文档缓存")
		}
	}
	old := open()
	clk = clk.Add(lastDocsOfflineTTL + time.Minute)
	recent := open()
	if has(old) || !has(recent) {
		t.Fatalf("断线超过期限的应清、刚断线的应留：old=%v recent=%v", has(old), has(recent))
	}
	m.docsMu.Lock()
	n := len(m.lastDocs)
	m.docsMu.Unlock()
	if n != 1 {
		t.Fatalf("应只剩 1 台，得 %d", n)
	}
}

// 建流时就暂缓（面板重启后 lastDocs 是空的、Hello 报 B 在跑）：这一轮整台不排配置，B 仍按节点端报的记在 cfgWant 里，
// 不能只带 A 把 B 停掉。
func TestSessionHeldAtOpen(t *testing.T) {
	docA, docB := mkDoc(nodeA, 'a'), mkDoc(nodeB, 'b')
	b := newFakeBackend()
	b.setConfigs(rosterServerID, []NodeConfigDoc{docA, {NodeID: nodeB, Hold: true}})
	_, s := openRosterSession(t, b, Hello{Features: []string{FeatureRuleSets},
		AppliedConfigs: map[uuid.UUID]string{nodeA: docA.SHA256, nodeB: docB.SHA256}})
	defer s.Close(ErrSessionPeerGone)
	for _, msg := range pending(s) {
		if msg.Kind == OutConfig {
			t.Fatalf("重现不出 B 的文档时这一轮应整台不排配置：%+v", msg.Config.Nodes)
		}
	}
	s.mu.Lock()
	got := s.cfgWant[nodeB]
	s.mu.Unlock()
	if got != docB.SHA256 {
		t.Fatalf("B 应仍记在 cfgWant 里：%q", got)
	}
}

// 建流时与节点端一致（这一轮不发）也要记下整份文档：之后 B 暂缓时沿用它，A 照常更新。
func TestSessionRemembersAlignedDocs(t *testing.T) {
	docA, docB := mkDoc(nodeA, 'a'), mkDoc(nodeB, 'b')
	b := newFakeBackend()
	b.setConfigs(rosterServerID, []NodeConfigDoc{docA, docB})
	_, s := openRosterSession(t, b, Hello{Features: []string{FeatureRuleSets},
		AppliedConfigs: map[uuid.UUID]string{nodeA: docA.SHA256, nodeB: docB.SHA256}})
	defer s.Close(ErrSessionPeerGone)
	for _, msg := range pending(s) {
		if msg.Kind == OutConfig {
			t.Fatalf("与节点端一致时不应发配置：%+v", msg.Config.Nodes)
		}
	}
	seq, _ := sessionSeqs(s)
	docA2 := mkDoc(nodeA, 'c')
	s.applyConfig(seq+1, []NodeConfigDoc{docA2, {NodeID: nodeB, Hold: true}})
	msgs := pending(s)
	if len(msgs) != 1 || msgs[0].Kind != OutConfig || len(msgs[0].Config.Nodes) != 2 {
		t.Fatalf("A 应照常更新、B 沿用：%+v", msgs)
	}
	for _, d := range msgs[0].Config.Nodes {
		if want := map[uuid.UUID]string{nodeA: docA2.SHA256, nodeB: docB.SHA256}[d.NodeID]; d.SHA256 != want {
			t.Fatalf("节点 %s 的摘要 %s，期望 %s", d.NodeID, d.SHA256, want)
		}
	}
}

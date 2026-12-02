package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// fakeGeoSets 是按国家给网段的桩：pending 里的国家还没算好。
type fakeGeoSets struct {
	sets    map[string][]netip.Prefix
	pending map[string]bool
	failErr error
	version int64
	ready   []func()
}

func (f *fakeGeoSets) CountryPrefixes(code string) ([]netip.Prefix, int64, bool, error) {
	if f.pending[code] {
		return nil, 0, false, f.failErr
	}
	return f.sets[code], f.version, true, nil
}

func (f *fakeGeoSets) OnReady(fn func()) { f.ready = append(f.ready, fn) }

func geoDoc(t *testing.T, matcher string) NodeConfigDoc {
	t.Helper()
	body := `{"protocol":"vless","server_port":443,"final":"direct","outbounds":[],"routes":[{"outbound":"block","matcher":` + matcher + `}]}`
	sum := sha256.Sum256([]byte(body))
	return NodeConfigDoc{NodeID: uuid.New(), NodeType: "vless", JSON: []byte(body), SHA256: hex.EncodeToString(sum[:])}
}

func TestWithRuleSetsRewritesGeoIP(t *testing.T) {
	geo := &fakeGeoSets{version: 7, sets: map[string][]netip.Prefix{
		"cn": {netip.MustParsePrefix("1.0.1.0/24"), netip.MustParsePrefix("2001:250::/35")},
	}}
	s := &Service{}
	s.geoSets = geo
	in := geoDoc(t, `{"geoip":["CN","private","cn"],"port":[443]}`)
	out, err := withRuleSets(in, s.resolveRuleSet)
	if err != nil {
		t.Fatal(err)
	}
	if out.SHA256 == in.SHA256 {
		t.Fatal("改写后摘要应变")
	}
	sum := sha256.Sum256(out.JSON)
	if out.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("摘要应是新 JSON 的")
	}
	var doc struct {
		RuleSets map[string]string `json:"rule_sets"`
		Routes   []struct {
			Matcher map[string]any `json:"matcher"`
		} `json:"routes"`
	}
	if err := json.Unmarshal(out.JSON, &doc); err != nil {
		t.Fatal(err)
	}
	m := doc.Routes[0].Matcher
	if _, has := m["geoip"]; has {
		t.Fatal("geoip 应被改写掉")
	}
	names, _ := m["rule_set"].([]any)
	if len(names) != 2 || names[0] != "geoip-cn" || names[1] != "geoip-private" {
		t.Fatalf("rule_set 应是去重、小写的两项，得 %v", m["rule_set"])
	}
	if m["port"] == nil {
		t.Fatal("同一条规则的其他条件应保留")
	}
	if len(doc.RuleSets) != 2 || len(out.RuleSets) != 2 {
		t.Fatalf("应引用两个规则集：%v / %d", doc.RuleSets, len(out.RuleSets))
	}
	for _, rs := range out.RuleSets {
		sum := sha256.Sum256(rs.Content)
		if rs.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatal("规则集摘要应是内容的 SHA-256")
		}
		var c struct {
			IPCIDR []string `json:"ip_cidr"`
		}
		if err := json.Unmarshal(rs.Content, &c); err != nil || len(c.IPCIDR) == 0 {
			t.Fatalf("规则集内容应是 ip_cidr 列表：%s", rs.Content)
		}
		for _, p := range c.IPCIDR {
			if _, err := netip.ParsePrefix(p); err != nil {
				t.Fatalf("坏网段 %q", p)
			}
		}
	}
	if doc.RuleSets["geoip-cn"] == doc.RuleSets["geoip-private"] {
		t.Fatal("两个规则集摘要应不同")
	}

	// 同一版本再取：编码结果来自缓存（同一底层内容）
	again, err := withRuleSets(in, s.resolveRuleSet)
	if err != nil || again.SHA256 != out.SHA256 {
		t.Fatalf("同版本应得同一份文档：%v", err)
	}

	// 没有 geoip 条件的文档原样返回
	plain := geoDoc(t, `{"port":[443]}`)
	if got, err := withRuleSets(plain, s.resolveRuleSet); err != nil || got.SHA256 != plain.SHA256 || got.RuleSets != nil {
		t.Fatalf("没有 geoip 不应改：%v", err)
	}
}

func TestWithRuleSetsPendingAndErrors(t *testing.T) {
	s := &Service{}
	// 没装配国家网段：private 照样能用，国家码报错
	if _, err := withRuleSets(geoDoc(t, `{"geoip":"private"}`), s.resolveRuleSet); err != nil {
		t.Fatalf("private 不需要库：%v", err)
	}
	if _, err := withRuleSets(geoDoc(t, `{"geoip":"cn"}`), s.resolveRuleSet); err == nil || errors.Is(err, errRuleSetPending) {
		t.Fatalf("没有库时国家码应是配置错误：%v", err)
	}
	// 还在算：暂缓
	s.geoSets = &fakeGeoSets{pending: map[string]bool{"jp": true}}
	if _, err := withRuleSets(geoDoc(t, `{"geoip":"jp"}`), s.resolveRuleSet); !errors.Is(err, errRuleSetPending) {
		t.Fatalf("还在算应返回 errRuleSetPending：%v", err)
	}
	// 遍历失败且还没有结果：是错误（节点跳过写原因），不是暂缓，不能卡住整台服务器
	s.geoSets = &fakeGeoSets{pending: map[string]bool{"jp": true}, failErr: errors.New("mmdb 坏了")}
	if _, err := withRuleSets(geoDoc(t, `{"geoip":"jp"}`), s.resolveRuleSet); err == nil || errors.Is(err, errRuleSetPending) || !strings.Contains(err.Error(), "mmdb 坏了") {
		t.Fatalf("遍历失败应是带原因的错误：%v", err)
	}
	// 超过单个规则集上限
	big := make([]netip.Prefix, 0, 200000)
	for i := 0; i < 200000; i++ {
		big = append(big, netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(i >> 16), byte(i >> 8), byte(i), 0}), 24))
	}
	s.geoSets = &fakeGeoSets{version: 1, sets: map[string][]netip.Prefix{"us": big}}
	s.ruleSets = ruleSetCache{}
	_, err := withRuleSets(geoDoc(t, `{"geoip":"us"}`), s.resolveRuleSet)
	if err == nil || !strings.Contains(err.Error(), "太多") {
		t.Fatalf("超限应报错：%v", err)
	}
}

// assembleServerConfigs：用到 geoip 的节点「还在算」记为暂缓（Hold），算好就带上规则集；没用 geoip 的节点不受影响。
func TestAssembleHoldsPendingGeoIP(t *testing.T) {
	srv, geoNode, plainNode := uuid.New(), uuid.New(), uuid.New()
	proto, nodeType, port := "{}", "vless", 443
	rows := []repo.ConfigNodeRow{
		{ServerID: srv, NodeID: &geoNode, NodeType: &nodeType, ServerPort: &port, ProtocolConfig: &proto},
		{ServerID: srv, NodeID: &plainNode, NodeType: &nodeType, ServerPort: &port, ProtocolConfig: &proto},
	}
	layers := map[uuid.UUID][]routingLayer{geoNode: {{
		source: RoutingSource{Scope: routingScopeGlobal},
		routes: []RoutingRule{{Matcher: json.RawMessage(`{"geoip":["cn"]}`), OutboundTag: "block", Enabled: true}},
	}}}
	pendingRS := func(string, string) (RuleSetData, error) { return RuleSetData{}, errRuleSetPending }
	out, skips := assembleServerConfigs(rows, layers, map[uuid.UUID][]echDocKey{}, map[uuid.UUID]string{}, nil, nil, pendingRS)
	if sk, ok := skips[geoNode]; !ok || !sk.Hold || sk.ServerID != srv {
		t.Fatalf("还在算应记为暂缓：%+v", skips)
	}
	if len(out[srv]) != 1 || out[srv][0].NodeID != plainNode {
		t.Fatalf("没用 geoip 的节点照常组装：%+v", out[srv])
	}

	set := RuleSetData{SHA256: strings.Repeat("c", 64), Content: []byte(`{"ip_cidr":["1.0.1.0/24"]}`)}
	out, skips = assembleServerConfigs(rows, layers, map[uuid.UUID][]echDocKey{}, map[uuid.UUID]string{}, nil, nil,
		func(string, string) (RuleSetData, error) { return set, nil })
	if len(skips) != 0 || len(out[srv]) != 2 {
		t.Fatalf("算好后两个节点都应组装：%+v %+v", skips, out[srv])
	}
	for _, d := range out[srv] {
		if d.NodeID == geoNode && (len(d.RuleSets) != 1 || !strings.Contains(string(d.JSON), `"rule_sets":{"geoip-cn":"`+set.SHA256+`"}`)) {
			t.Fatalf("geoip 节点应引用规则集：%s", d.JSON)
		}
	}
}

func TestSessionSendsMissingRuleSets(t *testing.T) {
	setA := RuleSetData{SHA256: strings.Repeat("a", 64), Content: []byte(`{"ip_cidr":["1.0.0.0/8"]}`)}
	setB := RuleSetData{SHA256: strings.Repeat("b", 64), Content: []byte(`{"ip_cidr":["2.0.0.0/8"]}`)}
	b := newFakeBackend()
	m, s := openRosterSession(t, b, Hello{Features: []string{FeatureRuleSets}, RuleSetSHA256: []string{setA.SHA256}})
	drainSession(t, s)

	doc := mkDoc(nodeA, 'a')
	doc.RuleSets = []RuleSetData{setB, setA}
	s.applyConfig(m.seq.Add(1), []NodeConfigDoc{doc})
	msgs := pending(s)
	if len(msgs) != 1 || msgs[0].Kind != OutConfig {
		t.Fatalf("应排一条配置，得 %d", len(msgs))
	}
	if got := msgs[0].Config.RuleSets; len(got) != 1 || got[0].SHA256 != setB.SHA256 {
		t.Fatalf("只补发节点没有的 B，得 %v", got)
	}

	// 已发过的不再发
	doc2 := mkDoc(nodeA, 'c')
	doc2.RuleSets = []RuleSetData{setA, setB}
	s.applyConfig(m.seq.Add(1), []NodeConfigDoc{doc2})
	msgs = pending(s)
	if len(msgs) != 1 || len(msgs[0].Config.RuleSets) != 0 {
		t.Fatalf("A、B 都已有，不应再带规则集：%v", msgs)
	}
}

func TestSessionWithoutFeatureGetsNoRuleSets(t *testing.T) {
	b := newFakeBackend()
	m, s := openRosterSession(t, b, Hello{})
	drainSession(t, s)
	doc := mkDoc(nodeA, 'a')
	doc.RuleSets = []RuleSetData{{SHA256: strings.Repeat("a", 64), Content: []byte(`{}`)}}
	s.applyConfig(m.seq.Add(1), []NodeConfigDoc{doc})
	msgs := pending(s)
	if len(msgs) != 1 || len(msgs[0].Config.RuleSets) != 0 {
		t.Fatalf("没协商 rule_sets_v1 不应带规则集")
	}
}

func TestSessionHoldSkipsRound(t *testing.T) {
	b := newFakeBackend()
	m, s := openRosterSession(t, b, Hello{Features: []string{FeatureRuleSets}})
	drainSession(t, s)
	s.applyConfig(m.seq.Add(1), []NodeConfigDoc{mkDoc(nodeA, 'a'), {NodeID: nodeB, Hold: true}})
	if msgs := pending(s); len(msgs) != 0 {
		t.Fatalf("有暂缓节点时这一轮不应发配置，得 %d 条", len(msgs))
	}
	// 算好后的下一轮照常发
	s.applyConfig(m.seq.Add(1), []NodeConfigDoc{mkDoc(nodeA, 'a'), mkDoc(nodeB, 'b')})
	if msgs := pending(s); len(msgs) != 1 || len(msgs[0].Config.Nodes) != 2 {
		t.Fatalf("下一轮应发两节点的配置")
	}
}

func TestUseGeoIPSetsTriggersRecompute(t *testing.T) {
	geo := &fakeGeoSets{}
	sess := &fakeTombstones{}
	s := &Service{}
	s.UseSessions(sess)
	s.UseGeoIPSets(geo)
	if len(geo.ready) != 1 {
		t.Fatal("应登记一个算完回调")
	}
	geo.ready[0]()
	if sess.configChanged != 1 {
		t.Fatalf("算完应让会话重算一次，得 %d", sess.configChanged)
	}
}

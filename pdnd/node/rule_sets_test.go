package node

import (
	"os"
	"path/filepath"
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/panel"
)

const testRuleSetContent = `{"domain_suffix":["cn.example"],"ip_cidr":["198.51.100.0/24"]}`

func ruleSetEvent(content string) (string, panel.Event) {
	sha := contentDigest([]byte(content))
	return sha, panel.Event{Kind: panel.EventRuleSets, RuleSets: &nodev1.RuleSets{
		Sets: []*nodev1.RuleSet{{Sha256: sha, Content: []byte(content)}},
	}}
}

func ruleSetConfig(t *testing.T, sha string) *nodev1.NodeConfig {
	t.Helper()
	return nodeConfig(t, "n1", "vless", map[string]any{
		"server_port": 18091,
		"rule_sets":   map[string]any{"cn": sha},
		"routes":      []any{map[string]any{"matcher": map[string]any{"rule_set": "cn"}, "outbound": "direct"}},
	})
}

// 先有规则集再来配置：装上，内核拿到编译好的规则集。
func TestRuleSetsDeliveredBeforeConfig(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, t.TempDir())
	ts.welcome()
	sha, ev := ruleSetEvent(testRuleSetContent)
	ts.handleEvent(ev)
	assertStrings(t, "Hello 报的规则集", ts.RuleSetsHave(), sha)

	ts.config(ruleSetConfig(t, sha))
	n := ts.node(t, "n1")
	if !n.started || n.failed != nil {
		t.Fatalf("应装上：started=%v failed=%v", n.started, n.failed)
	}
	k.mu.Lock()
	in := k.inbounds[n.tag]
	k.mu.Unlock()
	if in == nil || in.routing == nil || in.routing.RuleSets["cn"] == nil {
		t.Fatal("内核应拿到名为 cn 的规则集")
	}
}

// 配置先到、规则集没到：记 rule_set_missing；规则集一到下一个内务节拍就重试装上（不等退避）。
func TestRuleSetMissingRetriesWhenSetArrives(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	ts.welcome()
	sha, ev := ruleSetEvent(testRuleSetContent)
	ts.config(ruleSetConfig(t, sha))
	n := ts.node(t, "n1")
	if n.started || n.failed == nil || n.failed.reason != reasonRuleSetMissing {
		t.Fatalf("缺规则集应失败并记原因：started=%v failed=%+v", n.started, n.failed)
	}
	ts.handleEvent(ev)
	ts.housekeeping()
	if !n.started || n.failed != nil {
		t.Fatalf("规则集到了应立即重试装上：started=%v failed=%+v", n.started, n.failed)
	}
}

// 摘要对不上、内容坏的规则集不收；已有的不受影响。
func TestRuleSetStoreRejectsBadContent(t *testing.T) {
	st := newRuleSetStore(t.TempDir())
	good := []byte(testRuleSetContent)
	if err := st.put(contentDigest(good), good); err != nil {
		t.Fatal(err)
	}
	if err := st.put(contentDigest([]byte("x")), good); err == nil {
		t.Fatal("摘要不符应拒绝")
	}
	bad := []byte(`{"geoip":["cn"]}`)
	if err := st.put(contentDigest(bad), bad); err == nil {
		t.Fatal("内容坏应拒绝")
	}
	if len(st.have) != 1 {
		t.Fatalf("只应有一份：%v", st.have)
	}
}

// 冷启动：内存里没有，从落盘读回；落盘被改坏的删掉并报缺。
func TestRuleSetStoreLoadsFromDisk(t *testing.T) {
	dir := t.TempDir()
	good := []byte(testRuleSetContent)
	sha := contentDigest(good)
	if err := newRuleSetStore(dir).put(sha, good); err != nil {
		t.Fatal(err)
	}
	st := newRuleSetStore(dir)
	assertStrings(t, "冷启动报的规则集", st.have, sha)
	if _, err := st.get(sha); err != nil {
		t.Fatalf("应从落盘读回：%v", err)
	}

	st2 := newRuleSetStore(dir)
	if err := os.WriteFile(filepath.Join(dir, "rulesets", sha+".json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := st2.get(sha)
	if ae, ok := err.(*applyError); !ok || ae.reason != reasonRuleSetMissing {
		t.Fatalf("落盘被改坏应报缺：%v", err)
	}
	if len(st2.have) != 0 {
		t.Fatalf("坏文件应已删掉：%v", st2.have)
	}
}

// 流断开时清掉没被引用的规则集；在用的、待重试配置引用的都留着。
func TestRuleSetsPrunedOnDisconnect(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, t.TempDir())
	ts.welcome()
	used, ev := ruleSetEvent(testRuleSetContent)
	ts.handleEvent(ev)
	unused, ev2 := ruleSetEvent(`{"domain":["other.example"]}`)
	ts.handleEvent(ev2)
	ts.config(ruleSetConfig(t, used))
	assertStrings(t, "断开前", ts.RuleSetsHave(), sortedPair(used, unused)...)
	ts.disconnect()
	assertStrings(t, "断开后", ts.RuleSetsHave(), used)
}

func sortedPair(a, b string) []string {
	if a < b {
		return []string{a, b}
	}
	return []string{b, a}
}

package node

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/route"
)

// 分流规则集的端到端用例：真 NativeCore、真 socks 入站、真分流 Runtime。规则集内容是面板展开 geoip / geosite 之后的形状
// （网段与域名后缀），这里用虚构的小数据：「域名分类」只有 localhost，「国家网段」先是文档段、后换成回环段。

const ruleSetUser = "6f1e0c1a-2b3d-4c5e-8f70-0000000000c1"

func ruleSetEvent(sets ...[2]string) panel.Event {
	msg := &nodev1.RuleSets{}
	for _, s := range sets {
		msg.Sets = append(msg.Sets, &nodev1.RuleSet{Sha256: s[0], Content: []byte(s[1])})
	}
	return panel.Event{Kind: panel.EventRuleSets, RuleSets: msg}
}

// goodSet 是摘要与内容对得上的一份规则集。
func goodSet(content string) [2]string { return [2]string{contentDigest([]byte(content)), content} }

// ruleSetDoc 是带两条规则集规则的 socks 节点配置：命中「域名分类」或「国家网段」的走 block，其余直连。
func ruleSetDoc(t *testing.T, port int, geosite, geoip string) *nodev1.NodeConfig {
	t.Helper()
	return nodeConfig(t, "rs-node", "socks", map[string]any{
		"server_port": port,
		"rule_sets":   map[string]any{"geosite-test": geosite, "geoip-test": geoip},
		"routes": []any{
			map[string]any{"matcher": map[string]any{"rule_set": []any{"geosite-test"}}, "outbound": "block"},
			map[string]any{"matcher": map[string]any{"rule_set": "geoip-test"}, "outbound": "block"},
		},
		"final": "direct",
	})
}

// dialSOCKSDomain 同 dialSOCKSTunnel，CONNECT 的目标写成域名。
func dialSOCKSDomain(t *testing.T, port int, credential, host string, targetPort int) (net.Conn, error) {
	t.Helper()
	conn := dialInbound(t, port)
	fail := func(err error) (net.Conn, error) {
		_ = conn.Close()
		return nil, err
	}
	auth := []byte{5, 1, 2, 1, byte(len(credential))}
	auth = append(auth, credential...)
	auth = append(auth, byte(len(credential)))
	auth = append(auth, credential...)
	if _, err := conn.Write(auth); err != nil {
		return fail(err)
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(conn, reply); err != nil || reply[1] != 2 || reply[3] != 0 {
		return fail(errors.New("SOCKS5 认证失败"))
	}
	req := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	req = binary.BigEndian.AppendUint16(req, uint16(targetPort))
	if _, err := conn.Write(req); err != nil {
		return fail(err)
	}
	head := make([]byte, 10)
	if _, err := io.ReadFull(conn, head); err != nil || head[1] != 0 {
		return fail(errors.New("SOCKS5 CONNECT 失败"))
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// tunnelWorks 报告经入站到回声服务的隧道通不通。
func tunnelWorks(conn net.Conn, err error) bool {
	if err != nil {
		return false
	}
	defer conn.Close()
	return tunnelEchoes(conn)
}

// 规则集先到、配置后到：经真 Runtime 分流，域名命中「域名分类」、IP 命中「国家网段」的都被拦，
// 都不命中的照常直连；只换规则集（分流热换）后新规则立即生效。
func TestRuleSetsRouteThroughRealKernel(t *testing.T) {
	allowLoopbackTargets(t)
	echo := startEchoServer(t)
	ts := newTestServer(t, newNativeKernel(t), t.TempDir())
	ts.welcome()
	port := reservePort(t)

	site, geoDoc := goodSet(`{"domain_suffix":["localhost"]}`), goodSet(`{"ip_cidr":["192.0.2.0/24","2001:db8::/32"]}`)
	ts.handleEvent(ruleSetEvent(site, geoDoc))
	assertStrings(t, "Hello 报的规则集", ts.RuleSetsHave(), sortedDigests(site[0], geoDoc[0])...)
	ts.config(ruleSetDoc(t, port, site[0], geoDoc[0]))
	ts.usersFull("rs-node", "v1", ruleSetUser)
	n := ts.node(t, "rs-node")
	if !n.started || n.failed != nil {
		t.Fatalf("应装上：started=%v failed=%+v", n.started, n.failed)
	}

	if !tunnelWorks(dialSOCKSTunnel(t, port, ruleSetUser, echo)) {
		t.Fatal("IP 不在国家网段里，应直连")
	}
	if tunnelWorks(dialSOCKSDomain(t, port, ruleSetUser, "localhost", echo.Port)) {
		t.Fatal("localhost 在域名分类里，应被拦")
	}

	// 国家网段换成回环段：只是分流变了，热换，127.0.0.1 立即被拦
	geoLoop := goodSet(`{"ip_cidr":["127.0.0.0/8"]}`)
	ts.handleEvent(ruleSetEvent(geoLoop))
	ts.config(ruleSetDoc(t, port, site[0], geoLoop[0]))
	if !n.started || n.failed != nil || !n.hotRouting {
		t.Fatalf("只换规则集应热换分流：started=%v failed=%+v hot=%v", n.started, n.failed, n.hotRouting)
	}
	if tunnelWorks(dialSOCKSTunnel(t, port, ruleSetUser, echo)) {
		t.Fatal("换成回环段后 127.0.0.1 应被拦")
	}
}

// 规则集的摘要对不上或超过上限都收不下：配置报 rule_set_missing，旧配置照常服务；面板重发一份对的，
// 下一个内务节拍立即重装（不等退避），回执从 failed 变成 switched。
func TestRuleSetRejectedThenResent(t *testing.T) {
	allowLoopbackTargets(t)
	echo := startEchoServer(t)
	ts := newTestServer(t, newNativeKernel(t), "")
	ts.welcome()
	port := reservePort(t)
	site, geo := goodSet(`{"domain_suffix":["localhost"]}`), goodSet(`{"ip_cidr":["192.0.2.0/24"]}`)
	ts.handleEvent(ruleSetEvent(site, geo))
	ts.config(ruleSetDoc(t, port, site[0], geo[0]))
	ts.usersFull("rs-node", "v1", ruleSetUser)
	n := ts.node(t, "rs-node")
	if !n.started || n.failed != nil {
		t.Fatalf("前提：第一版应装上，failed=%+v", n.failed)
	}

	cases := []struct {
		name string
		bad  [2]string
	}{
		// 内容被改了一个字节（摘要是原内容的）
		{"摘要对不上", [2]string{contentDigest([]byte(`{"ip_cidr":["127.0.0.0/8"]}`)), `{"ip_cidr":["127.0.0.0/9"]}`}},
		// 摘要是对的，但超过上限
		{"超过上限", goodSet(`{"domain":["` + strings.Repeat("a", route.MaxRuleSetBytes) + `"]}`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts.handleEvent(ruleSetEvent(c.bad))
			if slices.Contains(ts.RuleSetsHave(), c.bad[0]) {
				t.Fatal("收不下的规则集不该报给面板")
			}
			next := ruleSetDoc(t, port, site[0], c.bad[0])
			ts.config(next)
			if n.failed == nil || n.failed.reason != reasonRuleSetMissing {
				t.Fatalf("应记 rule_set_missing，failed=%+v", n.failed)
			}
			want := "CONFIG_PHASE_FAILED:" + next.GetContentSha256()[:8] + ":" + reasonRuleSetMissing
			if acks := ts.link.acks("rs-node"); !slices.Contains(acks, want) {
				t.Fatalf("回执应带 rule_set_missing（面板据此重发），得 %v", acks)
			}
			if !tunnelWorks(dialSOCKSTunnel(t, port, ruleSetUser, echo)) {
				t.Fatal("新版装不上时旧配置应照常服务")
			}
		})
	}

	// 面板重发一份对的：立即重装，127.0.0.1 被拦
	fixed := goodSet(`{"ip_cidr":["127.0.0.0/8"]}`)
	next := ruleSetDoc(t, port, site[0], fixed[0])
	ts.config(next)
	ts.handleEvent(ruleSetEvent(fixed))
	ts.housekeeping()
	if n.failed != nil || n.appliedSHA != next.GetContentSha256() {
		t.Fatalf("规则集到了应立即重装，failed=%+v", n.failed)
	}
	if acks := ts.link.acks("rs-node"); !slices.Contains(acks, "CONFIG_PHASE_SWITCHED:"+next.GetContentSha256()[:8]) {
		t.Fatalf("重装后应报 switched，得 %v", acks)
	}
	if tunnelWorks(dialSOCKSTunnel(t, port, ruleSetUser, echo)) {
		t.Fatal("新规则集生效后 127.0.0.1 应被拦")
	}
}

// 落盘缓存：冷启动从盘上读回规则集装上缓存的配置；盘上被改坏的那份在用到时删掉、报缺（面板会重发），不装错的。
func TestRuleSetsColdStartFromDisk(t *testing.T) {
	dir := t.TempDir()
	port := reservePort(t)
	site, geo := goodSet(`{"domain_suffix":["localhost"]}`), goodSet(`{"ip_cidr":["192.0.2.0/24"]}`)
	first := newTestServer(t, newFakeKernel(), dir)
	first.welcome()
	first.handleEvent(ruleSetEvent(site, geo))
	first.config(ruleSetDoc(t, port, site[0], geo[0]))
	if n := first.node(t, "rs-node"); !n.started {
		t.Fatalf("前提：应装上，failed=%+v", n.failed)
	}

	k := newFakeKernel()
	again := newTestServer(t, k, dir)
	assertStrings(t, "冷启动报的规则集", again.RuleSetsHave(), sortedDigests(site[0], geo[0])...)
	again.Start()
	if n := again.node(t, "rs-node"); !n.started || !n.fromCache {
		t.Fatalf("冷启动应靠落盘的规则集装上，failed=%+v", n.failed)
	}
	k.mu.Lock()
	in := k.inbounds["rs-node"]
	k.mu.Unlock()
	if in == nil || in.routing == nil || len(in.routing.RuleSets) != 2 {
		t.Fatalf("内核应拿到两份规则集，得 %+v", in)
	}

	// 盘上那份国家网段被改坏
	if err := os.WriteFile(filepath.Join(dir, "rulesets", geo[0]+".json"), []byte(`{"ip_cidr":["0.0.0.0/0"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	third := newTestServer(t, newFakeKernel(), dir)
	third.Start()
	n := third.node(t, "rs-node")
	if n.started || n.failed == nil || n.failed.reason != reasonRuleSetMissing {
		t.Fatalf("盘上坏了的规则集应报缺、不装，started=%v failed=%+v", n.started, n.failed)
	}
	assertStrings(t, "坏文件删掉后报的规则集", third.RuleSetsHave(), site[0])
}

// 流断开时清掉没被引用的规则集；在服务的配置与待重试的配置引用的都留着。
func TestRuleSetsPrunedOnDisconnect(t *testing.T) {
	ts := newTestServer(t, newFakeKernel(), t.TempDir())
	ts.welcome()
	site, geo := goodSet(`{"domain_suffix":["localhost"]}`), goodSet(`{"ip_cidr":["192.0.2.0/24"]}`)
	unused := goodSet(`{"domain":["other.example"]}`)
	ts.handleEvent(ruleSetEvent(site, geo, unused))
	ts.config(ruleSetDoc(t, reservePort(t), site[0], geo[0]))
	// 第二个节点的配置引用一份还没到的规则集：装不上、待重试，它引用的 site 也要留着
	pending := goodSet(`{"ip_cidr":["198.51.100.0/24"]}`)
	other := nodeConfig(t, "other", "socks", map[string]any{
		"server_port": reservePort(t),
		"rule_sets":   map[string]any{"a": pending[0]},
		"routes":      []any{map[string]any{"matcher": map[string]any{"rule_set": "a"}, "outbound": "block"}},
	})
	ts.config(ruleSetDoc(t, reservePort(t), site[0], geo[0]), other)
	if f := ts.node(t, "other").failed; f == nil || f.reason != reasonRuleSetMissing {
		t.Fatalf("前提：other 应缺规则集，failed=%+v", f)
	}
	assertStrings(t, "断开前", ts.RuleSetsHave(), sortedDigests(site[0], geo[0], unused[0])...)
	ts.disconnect()
	assertStrings(t, "断开后", ts.RuleSetsHave(), sortedDigests(site[0], geo[0])...)
}

func sortedDigests(shas ...string) []string {
	out := slices.Clone(shas)
	slices.Sort(out)
	return out
}

// 规则集存储自己的防线：摘要格式不对不碰磁盘（拼成 ../ 路径时既不读也不删别处的文件）；
// 落盘失败照样可用，落盘恢复后下一次收到同一份会补写。
func TestRuleSetStoreGuards(t *testing.T) {
	root := t.TempDir()
	st := newRuleSetStore(root)
	victim := filepath.Join(root, "nodes", "n1", "config.json")
	if err := os.MkdirAll(filepath.Dir(victim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte(`{"domain_suffix":["victim.example"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.get("../nodes/n1/config"); err == nil {
		t.Fatal("格式不对的摘要应报错")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("别处的文件不应被删：%v", err)
	}

	// 规则集目录的位置先被一个普通文件占着：落盘失败，但内存里可用
	if err := os.WriteFile(filepath.Join(root, "rulesets"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	set := goodSet(`{"domain_suffix":["kept.example"]}`)
	if err := st.put(set[0], []byte(set[1])); !errors.Is(err, errRuleSetNotPersisted) {
		t.Fatalf("落盘失败应报 errRuleSetNotPersisted：%v", err)
	}
	if _, err := st.get(set[0]); err != nil {
		t.Fatalf("没落盘也应可用：%v", err)
	}
	if err := os.Remove(filepath.Join(root, "rulesets")); err != nil {
		t.Fatal(err)
	}
	if err := st.put(set[0], []byte(set[1])); err != nil {
		t.Fatalf("恢复后应补写：%v", err)
	}
	if got, err := os.ReadFile(st.path(set[0])); err != nil || string(got) != set[1] {
		t.Fatalf("落盘内容不对：%q %v", got, err)
	}
	if !slices.Equal(st.have, []string{set[0]}) {
		t.Fatalf("Hello 应报补写的这份：%v", st.have)
	}
}

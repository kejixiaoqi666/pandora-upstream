package node

import (
	"fmt"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// listen_ip 的取值口径与面板 takeListenIP 一致（面板另拒 0.0.0.0 与 ::，节点端把它们当「全部地址」收下，
// 老配置或手写配置不至于整节点装不上）。
func TestListenIPFrom(t *testing.T) {
	for _, tc := range []struct {
		raw     any
		present bool
		want    string
		bad     bool
	}{
		{present: false},
		{raw: nil, present: true},
		{raw: " ", present: true},
		{raw: "0.0.0.0", present: true},
		{raw: "::", present: true},
		{raw: " 192.0.2.10 ", present: true, want: "192.0.2.10"},
		{raw: "::ffff:192.0.2.10", present: true, want: "192.0.2.10"},
		{raw: "2001:db8::1", present: true, want: "2001:db8::1"},
		{raw: "224.0.0.1", present: true, bad: true},
		{raw: "fe80::1%eth0", present: true, bad: true},
		{raw: "example.com", present: true, bad: true},
		{raw: 1, present: true, bad: true},
	} {
		cfg := map[string]any{}
		if tc.present {
			cfg["listen_ip"] = tc.raw
		}
		got, err := listenIPFrom(cfg)
		if tc.bad != (err != nil) || got != tc.want {
			t.Errorf("%v → %q, %v；应为 %q, 拒绝=%v", tc.raw, got, err, tc.want, tc.bad)
		}
	}
}

// listen_ip 进入站配置的 Listen；改它要重建入站（端口要换地址重新绑，不能当分流热换）；不合法的值装不上。
func TestListenIPRebuildsInbound(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	ts.welcome()
	listenOf := func() string {
		k.mu.Lock()
		defer k.mu.Unlock()
		if in := k.inbounds["n1"]; in != nil {
			return in.cfg.Listen
		}
		return "<无入站>"
	}
	ts.config(nodeConfig(t, "n1", "vless", map[string]any{"server_port": 18081}))
	if got := listenOf(); got != "" {
		t.Fatalf("没给 listen_ip 应监听全部地址，得 %q", got)
	}
	built := k.addInboundCalls
	ts.config(nodeConfig(t, "n1", "vless", map[string]any{"server_port": 18081, "listen_ip": "192.0.2.10"}))
	if got := listenOf(); got != "192.0.2.10" {
		t.Fatalf("Listen 应为 192.0.2.10，得 %q", got)
	}
	if k.addInboundCalls == built || ts.node(t, "n1").hotRouting {
		t.Fatal("改 listen_ip 应重建入站，不是热换分流")
	}
	ts.config(nodeConfig(t, "n1", "vless", map[string]any{"server_port": 18081, "listen_ip": "224.0.0.1"}))
	if got := listenOf(); got != "192.0.2.10" || ts.node(t, "n1").lastApplyErr == nil {
		t.Fatalf("组播 listen_ip 应装不上、旧入站照常服务：Listen=%q err=%v", got, ts.node(t, "n1").lastApplyErr)
	}
}

// 心跳带出站组成员健康：只报已起来的节点；没起来的节点（入站没装上）不报，免得面板拿旧数据当现状。
func TestHeartbeatCarriesGroupHealthOfStartedNodes(t *testing.T) {
	k := newFakeKernel()
	k.groups = map[string][]core.GroupMemberHealth{
		"n1": {{Group: "g", Member: "a", Up: true}, {Group: "g", Member: "b", Up: false}},
		"n2": {{Group: "g", Member: "c", Up: true}},
	}
	ts := newTestServer(t, k, "")
	ts.welcome()
	k.failAddInbound = 1 // n2 先下发，第一次装入站失败：没起来
	ts.config(portConfig(t, "n2", "vless", 20002), portConfig(t, "n1", "vless", 20001))
	groupsOf := func() map[string][]string {
		ts.sendHeartbeat()
		got := map[string][]string{}
		for _, rt := range ts.link.lastHeartbeat().GetNodes() {
			got[rt.GetNodeId()] = nil
			for _, g := range rt.GetOutboundGroups() {
				got[rt.GetNodeId()] = append(got[rt.GetNodeId()], fmt.Sprintf("%s/%s:%v", g.GetGroup(), g.GetMember(), g.GetUp()))
			}
		}
		return got
	}
	got := groupsOf()
	assertStrings(t, "n1 的组健康", got["n1"], "g/a:true", "g/b:false")
	if _, ok := got["n2"]; !ok || len(got["n2"]) != 0 {
		t.Fatalf("没起来的 n2 不该报组健康：%v", got)
	}
	// 回滚也失败（入站状态未知）时节点记为没起来：内核里残留的组状态不能当现状报上去
	ts.node(t, "n1").markInboundLost()
	if got := groupsOf(); len(got["n1"]) != 0 {
		t.Fatalf("入站丢了以后不该再报组健康：%v", got["n1"])
	}
}

package node

import (
	"testing"
)

// 只有分流变了：热换分流，不重建入站（addInboundCalls 不增），在线用户表不丢。
func TestRoutingOnlyChangeSwapsRoutingWithoutRebuildingInbound(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	ts.welcome()

	base := map[string]any{"server_port": 18081, "tls": map[string]any{"server_name": "a.example.test"}}
	with := func(extra map[string]any) map[string]any {
		doc := map[string]any{}
		for key, v := range base {
			doc[key] = v
		}
		for key, v := range extra {
			doc[key] = v
		}
		return doc
	}
	ts.config(nodeConfig(t, "n1", "vless", with(nil)))
	ts.usersFull("n1", "v1", "u1", "u2")
	built := k.addInboundCalls
	if built == 0 {
		t.Fatal("第一次应当建入站")
	}

	// 加一条分流规则：入站不重建
	ts.config(nodeConfig(t, "n1", "vless", with(map[string]any{
		"routes": []any{map[string]any{"matcher": map[string]any{"ip_cidr": []any{"192.0.2.1/32"}}, "outbound": "direct"}},
	})))
	if !ts.node(t, "n1").hotRouting {
		t.Fatal("只改分流应记为热换")
	}
	if k.addInboundCalls != built {
		t.Fatalf("只改分流不该重建入站：%d → %d", built, k.addInboundCalls)
	}
	k.mu.Lock()
	in := k.inbounds[ts.node(t, "n1").tag]
	routes := 0
	users := 0
	if in != nil {
		if in.routing != nil {
			routes = len(in.routing.Routes)
		}
		users = len(in.users)
	}
	k.mu.Unlock()
	if routes != 1 {
		t.Fatalf("分流应已换成 1 条规则，得到 %d", routes)
	}
	if users != 2 {
		t.Fatalf("热换分流不该动用户表：%d", users)
	}
	if got := ts.node(t, "n1").appliedSHA; got == "" {
		t.Fatal("应记下已应用版本")
	}

	// 入站参数变了（端口）：走整代重建
	ts.config(nodeConfig(t, "n1", "vless", with(map[string]any{"server_port": 18082})))
	if ts.node(t, "n1").hotRouting {
		t.Fatal("整代重建后不该还记为热换")
	}
	if k.addInboundCalls == built {
		t.Fatal("端口变了应当重建入站")
	}
}

// 热换分流被内核拒绝：旧分流保留、入站不动、走坏版本台账（后续重试不重建入站）。
func TestRoutingOnlyChangeRejectedKeepsPreviousRouting(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	ts.welcome()
	ts.config(nodeConfig(t, "n1", "vless", map[string]any{"server_port": 18083}))
	built := k.addInboundCalls

	k.failSetRouting = 1
	ts.config(nodeConfig(t, "n1", "vless", map[string]any{
		"server_port": 18083,
		"routes":      []any{map[string]any{"matcher": map[string]any{"domain": []any{"x.example.test"}}, "outbound": "block"}},
	}))
	if k.addInboundCalls != built {
		t.Fatalf("分流被拒不该重建入站：%d → %d", built, k.addInboundCalls)
	}
	n := ts.node(t, "n1")
	if !n.started || n.failed == nil {
		t.Fatalf("旧配置应继续服务并记坏版本：started=%v failed=%v", n.started, n.failed)
	}
}

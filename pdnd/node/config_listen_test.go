package node

import "testing"

// listen_ip 的取值口径：IP 字面量；空、通配都是全部地址；组播、带 zone、非 IP 拒绝。
func TestListenIPFrom(t *testing.T) {
	for _, tc := range []struct {
		raw     any
		present bool
		want    string
		bad     bool
	}{
		{present: false, want: ""},
		{raw: nil, present: true, want: ""},
		{raw: " ", present: true, want: ""},
		{raw: "0.0.0.0", present: true, want: ""},
		{raw: "::", present: true, want: ""},
		{raw: "192.0.2.10", present: true, want: "192.0.2.10"},
		{raw: "::ffff:192.0.2.10", present: true, want: "192.0.2.10"},
		{raw: "2001:db8::1", present: true, want: "2001:db8::1"},
		{raw: "fe80::1%eth0", present: true, bad: true},
		{raw: "224.0.0.1", present: true, bad: true},
		{raw: "example.test", present: true, bad: true},
		{raw: 1, present: true, bad: true},
	} {
		cfg := map[string]any{}
		if tc.present {
			cfg["listen_ip"] = tc.raw
		}
		got, err := listenIPFrom(cfg)
		if tc.bad {
			if err == nil {
				t.Errorf("%v 应被拒绝", tc.raw)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%v → %q, %v；想要 %q", tc.raw, got, err, tc.want)
		}
	}
}

// listen_ip 是入站键：改它要重建入站，新入站带上监听地址。
func TestListenIPChangeRebuildsInbound(t *testing.T) {
	k := newFakeKernel()
	ts := newTestServer(t, k, "")
	ts.welcome()

	ts.config(nodeConfig(t, "n1", "vless", map[string]any{"server_port": 18082}))
	built := k.addInboundCalls
	ts.config(nodeConfig(t, "n1", "vless", map[string]any{"server_port": 18082, "listen_ip": "192.0.2.10"}))
	if ts.node(t, "n1").hotRouting {
		t.Fatal("改 listen_ip 不能当成只改分流")
	}
	if k.addInboundCalls == built {
		t.Fatal("改 listen_ip 应重建入站")
	}
	k.mu.Lock()
	in := k.inbounds[ts.node(t, "n1").tag]
	listen := ""
	if in != nil {
		listen = in.cfg.Listen
	}
	k.mu.Unlock()
	if listen != "192.0.2.10" {
		t.Fatalf("入站监听地址应为 192.0.2.10，得到 %q", listen)
	}
}

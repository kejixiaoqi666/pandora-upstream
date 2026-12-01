package render

import "testing"

// Shadowsocks 的 UDP over TCP：Clash Meta 写 udp-over-tcp + 版本 2，sing-box 写 udp_over_tcp 段；
// Premium、Stash 不写；没开不写；别的协议即使带了这个键也不写。
func TestSSUDPOverTCPRendering(t *testing.T) {
	const uuid = "5c0e5a43-9d55-4f5e-a3c7-1a0de0f1b399"
	ss := Node{Name: "s", Type: "shadowsocks", Host: "203.0.113.9", Port: 8388,
		Config: map[string]any{"method": "aes-128-gcm", "client_udp_over_tcp": true}}

	p, reason := nodeToClash(ss, uuid, false)
	if p == nil {
		t.Fatal(reason)
	}
	if p["udp-over-tcp"] != true || p["udp-over-tcp-version"] != 2 {
		t.Fatalf("Clash Meta 应写 udp-over-tcp 与版本 2: %v", p)
	}
	o, reason := nodeToSingbox(ss, uuid)
	if o == nil {
		t.Fatal(reason)
	}
	if got, _ := o["udp_over_tcp"].(map[string]any); !mapsEqual(got, map[string]any{"enabled": true, "version": 2}) {
		t.Fatalf("sing-box udp_over_tcp = %v", o["udp_over_tcp"])
	}
	if p, _ := nodeToClash(ss, uuid, true); p != nil && p["udp-over-tcp"] != nil {
		t.Fatalf("Premium 不该写: %v", p)
	}
	if p, _ := nodeToStash(ss, uuid); p != nil && (p["udp-over-tcp"] != nil || p["udp-over-tcp-version"] != nil) {
		t.Fatalf("Stash 不该写: %v", p)
	}

	off := ss
	off.Config = map[string]any{"method": "aes-128-gcm", "client_udp_over_tcp": false}
	if p, _ := nodeToClash(off, uuid, false); p["udp-over-tcp"] != nil {
		t.Fatalf("没开却写了: %v", p)
	}
	if o, _ := nodeToSingbox(off, uuid); o["udp_over_tcp"] != nil {
		t.Fatalf("sing-box 没开却写了: %v", o)
	}

	// 同时开了多路复用：sing-box 开了 udp_over_tcp 就忽略 multiplex，两种客户端都不写 UoT，只出多路复用。
	both := ss
	both.Config = map[string]any{"method": "aes-128-gcm", "client_udp_over_tcp": true, "client_mux_protocol": "h2mux"}
	if p, _ := nodeToClash(both, uuid, false); p["udp-over-tcp"] != nil || p["smux"] == nil {
		t.Fatalf("多路复用开着时 Clash 不该写 UoT: %v", p)
	}
	if o, _ := nodeToSingbox(both, uuid); o["udp_over_tcp"] != nil || o["multiplex"] == nil {
		t.Fatalf("多路复用开着时 sing-box 不该写 udp_over_tcp: %v", o)
	}

	trojan := Node{Name: "t", Type: "trojan", Host: "203.0.113.9", Port: 443,
		Config: map[string]any{"network": "tcp", "tls": float64(1), "client_udp_over_tcp": true}}
	if p, _ := nodeToClash(trojan, uuid, false); p != nil && p["udp-over-tcp"] != nil {
		t.Fatalf("非 Shadowsocks 不该写: %v", p)
	}
}

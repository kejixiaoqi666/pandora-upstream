package render

import "testing"

func TestSetClashClientParams(t *testing.T) {
	p := map[string]any{}
	setClashClientParams(p, "mieru", map[string]any{
		"client_multiplexing": "MULTIPLEXING_HIGH", "client_handshake_mode": "",
	})
	if p["multiplexing"] != "MULTIPLEXING_HIGH" {
		t.Fatalf("multiplexing: %v", p)
	}
	if _, ok := p["handshake-mode"]; ok {
		t.Fatalf("空值不该输出: %v", p)
	}

	p = map[string]any{}
	setClashClientParams(p, "anytls", map[string]any{"client_min_idle_session": float64(2), "client_idle_session_timeout": float64(60)})
	if p["min-idle-session"] != 2 || p["idle-session-timeout"] != 60 {
		t.Fatalf("anytls: %v", p)
	}

	p = map[string]any{}
	setClashClientParams(p, "tuic", map[string]any{"client_reduce_rtt": false, "client_udp_relay_mode": "quic"})
	if _, ok := p["reduce-rtt"]; ok || p["udp-relay-mode"] != "quic" {
		t.Fatalf("tuic: %v", p)
	}

	p = map[string]any{}
	setClashClientParams(p, "hysteria2", map[string]any{"client_bbr_profile": "aggressive"})
	if p["bbr-profile"] != "aggressive" {
		t.Fatalf("hy2: %v", p)
	}
}

// 多路复用：Clash Meta 写 smux、sing-box 写 multiplex；Premium 与 Stash 不写；没开、
// VLESS 带 Vision、不开放的协议都不写。
func TestMuxRendering(t *testing.T) {
	mux := map[string]any{"client_mux_protocol": "h2mux", "client_mux_max_connections": float64(14), "client_mux_padding": true}
	with := func(base map[string]any) map[string]any {
		cfg := map[string]any{}
		for k, v := range base {
			cfg[k] = v
		}
		for k, v := range mux {
			cfg[k] = v
		}
		return cfg
	}
	vmess := Node{Name: "m", Type: "vmess", Host: "203.0.113.9", Port: 10090, Config: with(map[string]any{"network": "tcp"})}
	ss := Node{Name: "s", Type: "shadowsocks", Host: "203.0.113.9", Port: 8388, Config: with(map[string]any{"method": "aes-128-gcm"})}
	const uuid = "5c0e5a43-9d55-4f5e-a3c7-1a0de0f1b399"

	for _, n := range []Node{vmess, ss} {
		p, reason := nodeToClash(n, uuid, false)
		if p == nil {
			t.Fatalf("%s: %s", n.Type, reason)
		}
		want := map[string]any{"enabled": true, "protocol": "h2mux", "max-connections": 14, "padding": true}
		if got, _ := p["smux"].(map[string]any); !mapsEqual(got, want) {
			t.Fatalf("%s Clash Meta smux = %v", n.Type, p["smux"])
		}
		o, reason := nodeToSingbox(n, uuid)
		if o == nil {
			t.Fatalf("%s sing-box: %s", n.Type, reason)
		}
		wantSB := map[string]any{"enabled": true, "protocol": "h2mux", "max_connections": 14, "padding": true}
		if got, _ := o["multiplex"].(map[string]any); !mapsEqual(got, wantSB) {
			t.Fatalf("%s sing-box multiplex = %v", n.Type, o["multiplex"])
		}
		if p, _ := nodeToClash(n, uuid, true); p != nil && p["smux"] != nil {
			t.Fatalf("%s Premium 不该写 smux: %v", n.Type, p)
		}
		if p, _ := nodeToStash(n, uuid); p != nil && p["smux"] != nil {
			t.Fatalf("%s Stash 不该写 smux: %v", n.Type, p)
		}
	}

	off := vmess
	off.Config = map[string]any{"network": "tcp", "client_mux_protocol": "", "client_mux_padding": true}
	if p, _ := nodeToClash(off, uuid, false); p["smux"] != nil {
		t.Fatalf("没开复用却写了: %v", p["smux"])
	}
	if muxOptions("vless", map[string]any{"flow": "xtls-rprx-vision", "client_mux_protocol": "h2mux"}) != nil {
		t.Fatal("VLESS 带 Vision 不该写复用")
	}
	if muxOptions("hysteria2", map[string]any{"client_mux_protocol": "h2mux"}) != nil {
		t.Fatal("不开放的协议不该写复用")
	}
	if o := muxOptions("trojan", map[string]any{"client_mux_protocol": "yamux"}); o == nil || o.maxConnections != 0 || o.padding {
		t.Fatalf("只开协议时其余用客户端默认: %+v", o)
	}
}

package v6core

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestTranslateVLESSTLSPositive(t *testing.T) {
	fileCert := map[string]any{"cert_mode": "file", "cert_path": "/tmp/c.pem", "key_path": "/tmp/k.pem"}
	cases := []struct {
		name     string
		raw      map[string]any
		wantMode string
		wantFlow string
	}{
		{
			name:     "tls_bool_file",
			raw:      mergeMap(fileCert, map[string]any{"tls": true}),
			wantMode: "file",
		},
		{
			name:     "security_tls_file",
			raw:      mergeMap(fileCert, map[string]any{"security": "tls"}),
			wantMode: "file",
		},
		{
			name:     "tls_bool_self_vision",
			raw:      map[string]any{"tls": true, "security": "none", "cert_mode": "self", "cert_pem": "CERT", "key_pem": "KEY", "flow": "xtls-rprx-vision"},
			wantMode: "self",
			wantFlow: "xtls-rprx-vision",
		},
		{
			name:     "security_tls_acme_flow_none",
			raw:      map[string]any{"security": "tls", "network": "tcp", "cert_mode": "acme", "cert_identifier": "node.example", "flow": "none"},
			wantMode: "acme",
			wantFlow: "none",
		},
	}
	wcfg, err := ParseWorkersSpec("auto")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := TranslateInbound(&core.InboundConfig{Protocol: "vless", Port: 443, Raw: tc.raw}, nil)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got.Protocol != "vless" || got.UsersProto != UsersProtoVLESS || !got.NeedsTLS || got.Network != "tcp" {
				t.Fatalf("unexpected spec: %#v", got)
			}
			if got.Cert.Mode != tc.wantMode || got.VLESSFlow != tc.wantFlow {
				t.Fatalf("certMode=%q flow=%q want %q/%q", got.Cert.Mode, got.VLESSFlow, tc.wantMode, tc.wantFlow)
			}
			wantArgs := []string{"--tls13-mode", "vless", "--listen", "0.0.0.0:443", "--allow-non-loopback"}
			if strings.Join(got.Args, " ") != strings.Join(wantArgs, " ") {
				t.Fatalf("args=%v want %v", got.Args, wantArgs)
			}
			dec := decideWorkers(got, nil, wcfg, 4)
			if dec.Effective != 4 || !dec.PinWorkers || dec.FallbackReason != "" {
				t.Fatalf("unexpected worker decision: %+v", dec)
			}
			data, secrets, err := RenderUsersFile(got, []core.User{{ID: 1, UUID: "550e8400-e29b-41d4-a716-446655440000"}})
			if err != nil {
				t.Fatal(err)
			}
			wantLine := "user\t1\tuuid\t550e8400-e29b-41d4-a716-446655440000"
			if tc.wantFlow != "" {
				wantLine += "\t" + tc.wantFlow
			}
			if !strings.Contains(string(data), wantLine+"\n") || len(secrets) != 1 {
				t.Fatalf("users=%q secrets=%v", string(data), secrets)
			}
		})
	}
}

func TestTranslateVLESSTLSNegative(t *testing.T) {
	fileCert := map[string]any{"cert_path": "/tmp/c.pem", "key_path": "/tmp/k.pem"}
	cases := []struct {
		name string
		raw  map[string]any
		want string
	}{
		{"missing_cert", map[string]any{"tls": true}, "certificate paths"},
		{"tls_and_reality_conflict", map[string]any{"tls": true, "security": "reality", "dest": "example.com:443", "server_names": []any{"example.com"}, "private_key": strings.Repeat("ab", 32)}, "mutually exclusive"},
		{"tls_false_security_tls", mergeMap(fileCert, map[string]any{"tls": false, "security": "tls"}), "conflicts with security=tls"},
		{"tls_true_security_bogus", mergeMap(fileCert, map[string]any{"tls": true, "security": "bogus"}), "unsupported vless security"},
		{"reality_dest_rejected", mergeMap(fileCert, map[string]any{"tls": true, "dest": "example.com:443"}), "rejects reality field"},
		{"reality_server_names_rejected", mergeMap(fileCert, map[string]any{"tls": true, "server_names": []any{"example.com"}}), "rejects reality field"},
		{"reality_private_key_rejected", mergeMap(fileCert, map[string]any{"tls": true, "private_key": strings.Repeat("ab", 32)}), "rejects reality field"},
		{"reality_short_ids_rejected", mergeMap(fileCert, map[string]any{"tls": true, "short_ids": []any{"abcd"}}), "rejects reality field"},
		{"reality_max_time_diff_rejected", mergeMap(fileCert, map[string]any{"tls": true, "max_time_diff": 60}), "rejects reality field"},
		{"plaintext_empty", map[string]any{}, "requires tls or reality"},
		{"plaintext_tls_false", map[string]any{"tls": false}, "requires tls or reality"},
		{"plaintext_security_none", map[string]any{"security": "none"}, "requires tls or reality"},
		{"non_tcp_network", mergeMap(fileCert, map[string]any{"tls": true, "network": "ws"}), "network unsupported"},
		{"xver_nonzero", mergeMap(fileCert, map[string]any{"tls": true, "xver": 1}), "xver unsupported"},
		{"fallback_nonempty", mergeMap(fileCert, map[string]any{"tls": true, "fallback": "127.0.0.1:80"}), "fallback unsupported"},
		{"invalid_flow", mergeMap(fileCert, map[string]any{"tls": true, "flow": "xtls-rprx-direct"}), "unsupported vless flow"},
		{"unknown_field", mergeMap(fileCert, map[string]any{"tls": true, "ws_settings": map[string]any{"path": "/"}}), "unsupported field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := TranslateInbound(&core.InboundConfig{Protocol: "vless", Port: 443, Raw: tc.raw}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want substring %q", err, tc.want)
			}
		})
	}
}

func TestTranslateTrojanPositiveAndNegative(t *testing.T) {
	fileCert := map[string]any{"cert_path": "/tmp/c.pem", "key_path": "/tmp/k.pem"}
	wcfg, err := ParseWorkersSpec("auto")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		raw      map[string]any
		wantMode string
	}{
		{"tls_bool", mergeMap(fileCert, map[string]any{"tls": true}), "file"},
		{"security_tls", mergeMap(fileCert, map[string]any{"security": "tls"}), "file"},
		{"security_none_tls_true", map[string]any{"security": "none", "tls": true, "cert_mode": "self", "cert_pem": "CERT", "key_pem": "KEY"}, "self"},
		{"acme_cert", map[string]any{"security": "tls", "network": "tcp", "cert_mode": "acme", "cert_identifier": "tr.example"}, "acme"},
	} {
		t.Run("pos_"+tc.name, func(t *testing.T) {
			got, err := TranslateInbound(&core.InboundConfig{Protocol: "trojan", Port: 8443, Raw: tc.raw}, nil)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got.Protocol != "trojan" || got.UsersProto != UsersProtoTrojan || !got.NeedsTLS || got.Network != "tcp" || got.Cert.Mode != tc.wantMode {
				t.Fatalf("unexpected spec: %#v", got)
			}
			wantArgs := []string{"--tls13-mode", "trojan", "--listen", "0.0.0.0:8443", "--allow-non-loopback"}
			if strings.Join(got.Args, " ") != strings.Join(wantArgs, " ") {
				t.Fatalf("args=%v want %v", got.Args, wantArgs)
			}
			data, secrets, err := RenderUsersFile(got, []core.User{{ID: 9, UUID: "trojan-pw-9", DeviceLimit: 3}})
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			if !strings.Contains(text, "user\t9\tpassword\ttrojan-pw-9\n") || !strings.Contains(text, "limit\t9\tdevices\t3\n") {
				t.Fatalf("users=%q", text)
			}
			if len(secrets) != 1 || secrets[0] != "trojan-pw-9" {
				t.Fatalf("secrets=%v", secrets)
			}
			dec := decideWorkers(got, nil, wcfg, 4)
			if dec.Effective != 4 || !dec.PinWorkers || dec.FallbackReason != "" {
				t.Fatalf("unexpected worker decision: %+v", dec)
			}
		})
	}

	for _, tc := range []struct {
		name string
		raw  map[string]any
		want string
	}{
		{"tls_false", mergeMap(fileCert, map[string]any{"tls": false}), "requires tls"},
		{"tls_missing", fileCert, "requires tls"},
		{"security_none_no_tls", mergeMap(fileCert, map[string]any{"security": "none"}), "requires tls"},
		{"security_reality", mergeMap(fileCert, map[string]any{"tls": true, "security": "reality"}), "security unsupported"},
		{"security_unknown", mergeMap(fileCert, map[string]any{"tls": true, "security": "xtls"}), "security unsupported"},
		{"missing_cert", map[string]any{"tls": true}, "certificate paths"},
		{"fallback_nonempty", mergeMap(fileCert, map[string]any{"tls": true, "fallback": "127.0.0.1:80"}), "fallback unsupported"},
		{"non_tcp_network", mergeMap(fileCert, map[string]any{"tls": true, "network": "ws"}), "network unsupported"},
		{"unknown_field_ws", mergeMap(fileCert, map[string]any{"tls": true, "ws_path": "/tr"}), "unsupported field"},
		{"unknown_field_dest", mergeMap(fileCert, map[string]any{"tls": true, "dest": "example.com:443"}), "unsupported field"},
	} {
		t.Run("neg_"+tc.name, func(t *testing.T) {
			_, err := TranslateInbound(&core.InboundConfig{Protocol: "trojan", Port: 8443, Raw: tc.raw}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want substring %q", err, tc.want)
			}
		})
	}
}

func TestTranslateSS2022RejectsInjectionAndNormalizes(t *testing.T) {
	raw16 := make([]byte, 16)
	canon16 := base64.StdEncoding.EncodeToString(raw16)
	for _, tc := range []struct {
		name string
		pw   string
	}{
		{"newline", canon16[:10] + "\n" + canon16[10:]},
		{"crlf", canon16[:10] + "\r\n" + canon16[10:]},
		{"tab", canon16 + "\t"},
		{"nul", canon16 + "\x00"},
		{"space", " " + canon16},
	} {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			_, err := TranslateInbound(&core.InboundConfig{
				Protocol: "shadowsocks",
				Port:     8388,
				Raw:      map[string]any{"method": "2022-blake3-aes-128-gcm", "password": tc.pw},
			}, nil)
			if err == nil || !strings.Contains(err.Error(), "invalid shadowsocks key") {
				t.Fatalf("err=%v want invalid shadowsocks key", err)
			}
		})
	}

	// 末尾非规范填充位（StdEncoding 会解码为全零 16 字节），规范化输出且保留原串供脱敏。
	nonCanon := canon16[:21] + "B=="
	got, err := TranslateInbound(&core.InboundConfig{
		Protocol: "shadowsocks",
		Port:     8388,
		Raw:      map[string]any{"method": "2022-blake3-aes-128-gcm", "password": nonCanon},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got.SS2022ServerB64 != canon16 {
		t.Fatalf("SS2022ServerB64=%q want %q", got.SS2022ServerB64, canon16)
	}
	if len(got.ExtraSecrets) != 1 || got.ExtraSecrets[0] != nonCanon {
		t.Fatalf("ExtraSecrets=%v want [%q]", got.ExtraSecrets, nonCanon)
	}
}

func TestTranslateStrictNonStringRejected(t *testing.T) {
	fileCert := map[string]any{"cert_path": "/tmp/c.pem", "key_path": "/tmp/k.pem"}
	privHex := strings.Repeat("ab", 32)
	cases := []struct {
		name  string
		proto string
		raw   map[string]any
		want  string
	}{
		{"top_level_protocol", "", map[string]any{"protocol": 123}, "protocol must be a string"},
		{"vless_security", "vless", map[string]any{"security": []any{"reality"}}, "security must be a string"},
		{"vless_network", "vless", mergeMap(fileCert, map[string]any{"tls": true, "network": []any{"ws"}}), "network must be a string"},
		{"vless_flow", "vless", mergeMap(fileCert, map[string]any{"tls": true, "flow": 123}), "flow must be a string"},
		{"vless_reality_dest", "vless", map[string]any{"security": "reality", "server_names": []any{"e.com"}, "dest": 443, "private_key": privHex}, "dest must be a string"},
		{"vless_reality_privkey", "vless", map[string]any{"security": "reality", "server_names": []any{"e.com"}, "dest": "e.com:443", "private_key": 123}, "private_key must be a string"},
		{"anytls_network", "anytls", mergeMap(fileCert, map[string]any{"tls": true, "network": []any{"ws"}}), "network must be a string"},
		{"anytls_security", "anytls", mergeMap(fileCert, map[string]any{"tls": true, "security": []any{"tls"}}), "security must be a string"},
		{"anytls_cert_mode", "anytls", mergeMap(fileCert, map[string]any{"tls": true, "cert_mode": 123}), "cert_mode must be a string"},
		{"trojan_network", "trojan", mergeMap(fileCert, map[string]any{"tls": true, "network": []any{"ws"}}), "network must be a string"},
		{"trojan_security", "trojan", mergeMap(fileCert, map[string]any{"tls": true, "security": []any{"tls"}}), "security must be a string"},
		{"trojan_key_path", "trojan", map[string]any{"tls": true, "cert_path": "/tmp/c", "key_path": 123}, "key_path must be a string"},
		{"hy2_network", "hysteria2", mergeMap(fileCert, map[string]any{"network": []any{"udp"}}), "network must be a string"},
		{"hy2_obfs_type", "hysteria2", mergeMap(fileCert, map[string]any{"obfs": map[string]any{"type": 123, "password": "pw"}}), "type must be a string"},
		{"hy2_obfs_password", "hysteria2", mergeMap(fileCert, map[string]any{"obfs": map[string]any{"type": "salamander", "password": 123}}), "password must be a string"},
		{"hy2_hop_ports", "hysteria2", mergeMap(fileCert, map[string]any{"hop_ports": 2000}), "hop_ports must be a string"},
		{"hy3_mode", "hy3", mergeMap(fileCert, map[string]any{"hy3_mode": 1}), "hy3_mode must be a string"},
		{"hy3_obfs2_type", "hy3", mergeMap(fileCert, map[string]any{"hy3_caps": []string{"obfs2"}, "obfs": map[string]any{"type": 123, "password": "pw"}}), "type must be a string"},
		{"ss_method", "shadowsocks", map[string]any{"method": 123, "password": base64.StdEncoding.EncodeToString(make([]byte, 16))}, "method must be a string"},
		{"ss_cipher", "shadowsocks", map[string]any{"cipher": 123, "password": base64.StdEncoding.EncodeToString(make([]byte, 16))}, "cipher must be a string"},
		{"ss_password", "shadowsocks", map[string]any{"method": "2022-blake3-aes-128-gcm", "password": 123}, "password must be a string"},
		{"tuic_network", "tuic", mergeMap(fileCert, map[string]any{"network": []any{"udp"}}), "network must be a string"},
		{"tuic_cc", "tuic", mergeMap(fileCert, map[string]any{"congestion_control": 123}), "congestion_control must be a string"},
		{"fless_security", "fless", map[string]any{"security": []any{"reality"}, "wire_version": 1, "carrier": "direct"}, "security must be a string"},
		{"fless_carrier", "fless", map[string]any{"security": "reality", "wire_version": 1, "carrier": 123}, "carrier must be a string"},
		{"fless_topology", "fless", map[string]any{"security": "reality", "wire_version": 1, "carrier": "direct", "dest": "e.com:443", "server_names": []any{"e.com"}, "private_key": privHex, "topology": []any{"asymmetric"}}, "topology must be a string"},
		{"fless_scope", "fless", map[string]any{"security": "reality", "wire_version": 1, "carrier": "direct", "dest": "e.com:443", "server_names": []any{"e.com"}, "private_key": privHex, "topology": "asymmetric", "scope": 123}, "scope must be a string"},
		{"fraw_mode", "fraw", mergeMap(fileCert, map[string]any{"wire_version": 1, "mode": 123, "tls": true}), "mode must be a string"},
		{"naive_network", "naive", mergeMap(fileCert, map[string]any{"tls": true, "network": []any{"tcp"}}), "network must be a string"},
		{"naive_security", "naive", mergeMap(fileCert, map[string]any{"tls": true, "security": []any{"none"}}), "security must be a string"},
		{"naive_fallback_empty_array", "naive", mergeMap(fileCert, map[string]any{"tls": true, "fallback": []any{}}), "fallback must be a string"},
		{"mieru_transport", "mieru", map[string]any{"transport": []any{"quic"}}, "transport must be a string"},
		// Codex P1-8：显式 null、cfg.Protocol 已设时的公共字段畸形、ss method+cipher 并存、空数组/对象禁用字段。
		{"vless_network_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "network": nil}), "network must be a string"},
		{"vless_flow_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "flow": nil}), "flow must be a string"},
		{"common_protocol_with_cfg_proto", "vless", mergeMap(fileCert, map[string]any{"tls": true, "protocol": 123}), "protocol must be a string"},
		{"common_listen_ip_int", "vless", mergeMap(fileCert, map[string]any{"tls": true, "listen_ip": 123}), "listen_ip must be a string"},
		{"common_server_name_slice", "vless", mergeMap(fileCert, map[string]any{"tls": true, "server_name": []string{"a"}}), "server_name must be a string"},
		{"common_fingerprint_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "fingerprint": nil}), "fingerprint must be a string"},
		{"common_public_key_map", "vless", mergeMap(fileCert, map[string]any{"tls": true, "public_key": map[string]any{}}), "public_key must be a string"},
		{"common_allow_insecure_str", "vless", mergeMap(fileCert, map[string]any{"tls": true, "allow_insecure": "true"}), "allow_insecure must be a boolean"},
		{"common_final_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "final": nil}), "final must be a string"},
		{"common_chain_empty_array", "vless", mergeMap(fileCert, map[string]any{"tls": true, "chain": []any{}}), "chain must be a string"},
		{"ss_valid_method_bad_cipher", "shadowsocks", map[string]any{"method": "2022-blake3-aes-128-gcm", "cipher": 123, "password": base64.StdEncoding.EncodeToString(make([]byte, 16))}, "cipher must be a string"},
		{"vless_fallback_empty_array", "vless", mergeMap(fileCert, map[string]any{"tls": true, "fallback": []any{}}), "fallback must be a string"},
		{"vless_tls_private_key_empty_array", "vless", mergeMap(fileCert, map[string]any{"tls": true, "private_key": []any{}}), "private_key must be a string"},
		{"vless_tls_dest_empty_map", "vless", mergeMap(fileCert, map[string]any{"tls": true, "dest": map[string]any{}}), "dest must be a string"},
		{"anytls_fallback_empty_array", "anytls", mergeMap(fileCert, map[string]any{"tls": true, "fallback": []any{}}), "fallback must be a string"},
		{"hy2_hop_ports_empty_array", "hysteria2", mergeMap(fileCert, map[string]any{"hop_ports": []any{}}), "hop_ports must be a string"},
		{"hy2_obfs_password_null", "hysteria2", mergeMap(fileCert, map[string]any{"obfs": map[string]any{"type": "salamander", "password": nil}}), "password must be a string"},
		{"hy2_hy3_mode_empty_array", "hysteria2", mergeMap(fileCert, map[string]any{"hy3_mode": []any{}}), "hy3_mode must be a string"},
		{"fless_standard_scope_empty_array", "fless", map[string]any{"security": "reality", "wire_version": 1, "carrier": "direct", "dest": "e.com:443", "server_names": []any{"e.com"}, "private_key": privHex, "scope": []any{}}, "scope must be a string"},
		{"fless_relay_empty_array", "fless", map[string]any{"security": "reality", "wire_version": 1, "carrier": "direct", "dest": "e.com:443", "server_names": []any{"e.com"}, "private_key": privHex, "relay": []any{}}, "relay must be a string"},
		{"trojan_fallback_empty_array", "trojan", mergeMap(fileCert, map[string]any{"tls": true, "fallback": []any{}}), "fallback must be a string"},
		{"tsubasa_network_null", "tsubasa", map[string]any{"network": nil}, "network must be a string"},
		{"tsubasa_obfs_null", "tsubasa", map[string]any{"obfs": nil}, "obfs must be a string"},
		{"tsubasa_upstream_null", "tsubasa", map[string]any{"upstream": nil}, "upstream must be a string"},
		{"tsubasa_dns_null", "tsubasa", map[string]any{"dns": nil}, "dns must be a string"},
		{"tsubasa_upstream_empty_array", "tsubasa", map[string]any{"upstream": []any{}}, "upstream must be a string"},
		// Codex Round-2 P1-8：清零剩余公共字段与 null 旁路。
		{"common_allow_insecure_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "allow_insecure": nil}), "allow_insecure must be a boolean"},
		{"common_speed_limit_kbps_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "speed_limit_kbps": nil}), "speed_limit_kbps must be an integer"},
		{"common_bandwidth_limit_mbps_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "bandwidth_limit_mbps": nil}), "bandwidth_limit_mbps must be an integer"},
		{"common_server_port_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "server_port": nil}), "server_port must be an integer"},
		{"common_cert_challenge_empty_array", "vless", mergeMap(fileCert, map[string]any{"tls": true, "cert_challenge": []any{}}), "cert_challenge must be a string"},
		{"common_dns_provider_empty_map", "vless", mergeMap(fileCert, map[string]any{"tls": true, "dns_provider": map[string]any{}}), "dns_provider must be a string"},
		{"common_dns_env_empty_array", "vless", mergeMap(fileCert, map[string]any{"tls": true, "dns_env": []any{}}), "dns_env must be a string map"},
		{"common_dns_env_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "dns_env": nil}), "dns_env must be a string map"},
		{"common_dns_env_non_string_value", "vless", mergeMap(fileCert, map[string]any{"tls": true, "dns_env": map[string]any{"TOKEN": 123}}), "dns_env values must be strings"},
		{"common_candidate_ips_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "candidate_ips": nil}), "candidate_ips must be a string array"},
		{"common_candidate_ips_non_string_elem", "vless", mergeMap(fileCert, map[string]any{"tls": true, "candidate_ips": []any{"192.0.2.1", 42}}), "candidate_ips must be a string array"},
		{"common_routes_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "routes": nil}), "routes must be an empty array"},
		{"common_outbounds_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "outbounds": nil}), "outbounds must be an empty array"},
		{"common_rule_sets_null", "vless", mergeMap(fileCert, map[string]any{"tls": true, "rule_sets": nil}), "rule_sets must be an empty array"},
		{"hy2_hop_interval_null", "hysteria2", mergeMap(fileCert, map[string]any{"hop_interval": nil}), "invalid hop_interval"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			listen := ""
			if tc.proto == "fless" && tc.name == "fless_scope" {
				listen = "203.0.113.1"
			}
			_, err := TranslateInbound(&core.InboundConfig{Protocol: tc.proto, Listen: listen, Port: 443, Raw: tc.raw}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want substring %q", err, tc.want)
			}
		})
	}
}

func TestRenderUsersNaiveRejectsColon(t *testing.T) {
	_, _, err := RenderUsersFile(&TranslatedInbound{UsersProto: UsersProtoNaive}, []core.User{{ID: 1, UUID: "user:pass"}})
	if err == nil || !strings.Contains(err.Error(), ":") {
		t.Fatalf("expected colon rejection, got %v", err)
	}
}

func TestRedactorExtendedPatterns(t *testing.T) {
	aes128B64 := "AbCdEfGhIjKlMnOp+/1234=="
	aes128URL := "AbCdEfGhIjKlMnOp-_1234=="
	hex64 := strings.Repeat("0a1b2c3d", 8)
	rawURL43 := "-a_bCdEfGhIjKlMnOpQrStUvWxYz0123456789+/_-A"
	padded44 := "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789+/01234="

	r := NewRedactor()
	msg := strings.Join([]string{
		"psk1=" + aes128B64,
		"standalone " + aes128URL,
		"priv " + strings.ToUpper(hex64),
		"url43 " + rawURL43,
		"pad44 " + padded44,
		"key=mykeyval",
		"secret=mysecretval",
		"obfs=myobfsval",
		"private_key=myprivval",
		"status=ok",
	}, " ")
	got := r.Redact(msg)
	for _, leaked := range []string{aes128B64, aes128URL, strings.ToUpper(hex64), rawURL43, padded44, "mykeyval", "mysecretval", "myobfsval", "myprivval"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("leaked %q in %q", leaked, got)
		}
	}
	if strings.Contains(got, "pad44 <redacted>=") {
		t.Fatalf("trailing '=' leaked in %q", got)
	}
	if !strings.Contains(got, "status=ok") {
		t.Fatalf("non-secret text altered: %q", got)
	}
}

func mergeMap(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

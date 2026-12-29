package v6core

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

func routingTabFromSpec(t *testing.T, spec *TranslatedInbound) string {
	t.Helper()
	var found []SecretFile
	for _, sf := range spec.SecretFiles {
		if sf.Flag == "--routing-file" {
			found = append(found, sf)
		}
	}
	if len(found) != 1 {
		t.Fatal("expected 1 --routing-file secret file, got")
	}
	if found[0].Name != "routing.tab" {
		t.Fatal("routing file name")
	}
	return string(found[0].Content)
}

func TestTranslateRoutingEmptyAndDefaultDirect(t *testing.T) {
	cases := []struct {
		name    string
		raw     map[string]any
		routing *core.Routing
	}{
		{"both_nil", nil, nil},
		{"empty_raw_envelope", map[string]any{"outbounds": []any{}, "routes": []any{}, "rule_sets": []any{}, "final": ""}, nil},
		{"raw_direct_only", map[string]any{"final": "direct"}, nil},
		{"typed_direct_only", nil, &core.Routing{Final: "direct"}},
		{"empty_envelope_with_typed_direct", map[string]any{"outbounds": []any{}, "routes": []any{}, "rule_sets": map[string]any{}}, &core.Routing{Final: "direct"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := &TranslatedInbound{}
			if err := translateRouting(tc.raw, tc.routing, spec); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(spec.SecretFiles) != 0 || len(spec.ExtraSecrets) != 0 {
				t.Fatal("expected no routing file/secrets, got files")
			}
		})
	}
}

func TestTranslateRoutingFinalBlockOnly(t *testing.T) {
	want := "version\t1\nfinal\tblock\n"
	specRaw := &TranslatedInbound{}
	if err := translateRouting(map[string]any{"final": "block"}, nil, specRaw); err != nil {
		t.Fatal(err)
	}
	if got := routingTabFromSpec(t, specRaw); got != want {
		t.Fatalf("raw got %q, want %q", got, want)
	}

	specTyped := &TranslatedInbound{}
	if err := translateRouting(nil, &core.Routing{Final: "block"}, specTyped); err != nil {
		t.Fatal(err)
	}
	if got := routingTabFromSpec(t, specTyped); got != want {
		t.Fatalf("typed got %q, want %q", got, want)
	}
}

func TestTranslateRoutingRawFullAndDeterministic(t *testing.T) {
	key16 := bytesOf(16, 0x11)
	key16B64 := base64.StdEncoding.EncodeToString(key16)
	key32a := bytesOf(32, 0x22)
	key32b := bytesOf(32, 0x33)
	key32aB64 := base64.StdEncoding.EncodeToString(key32a)
	key32bB64 := base64.StdEncoding.EncodeToString(key32b)
	multiPSK := key32aB64 + ":" + key32bB64

	raw := map[string]any{
		"outbounds": []any{
			map[string]any{
				"tag":  "egress-v4",
				"type": "direct",
				"settings": map[string]any{
					"domain_strategy": "prefer_ipv4",
					"send_through":    "192.0.2.10",
				},
			},
			map[string]any{
				"tag":  "dropper",
				"type": "block",
			},
			map[string]any{
				"tag":         "s5-up",
				"type":        "socks",
				"server":      "203.0.113.5",
				"server_port": json.Number("1080"),
				"settings": map[string]any{
					"username":     "alice",
					"password":     "p@ss/w0rd!",
					"send_through": "2001:db8::1",
				},
			},
			map[string]any{
				"tag":  "http-up",
				"type": "http",
				"settings": map[string]any{
					"server":       "proxy.example.test",
					"server_port":  8080,
					"tls":          false,
					"username":     "httpuser",
					"password":     "http&pass=1",
					"send_through": "192.0.2.11",
				},
			},
			map[string]any{
				"tag":  "ss-classic",
				"type": "ss",
				"settings": map[string]any{
					"server":      "198.51.100.2",
					"server_port": 8388,
					"cipher":      "chacha20-ietf-poly1305",
					"password":    "classic-secret-pw",
					"plugin":      "",
					"tls":         false,
				},
			},
			map[string]any{
				"tag":  "ss-2022-single",
				"type": "shadowsocks",
				"settings": map[string]any{
					"server":      "198.51.100.3",
					"server_port": 9443,
					"method":      "2022-blake3-aes-128-gcm",
					"password":    key16B64,
				},
			},
			map[string]any{
				"tag":  "ss-2022-multi",
				"type": "shadowsocks",
				"settings": map[string]any{
					"server":      "198.51.100.4",
					"server_port": 9444,
					"method":      "2022-blake3-aes-256-gcm",
					"password":    multiPSK,
				},
			},
		},
		"routes": []any{
			map[string]any{
				"outbound": "dropper",
				"matcher": map[string]any{
					"app_protocol":   "BitTorrent",
					"network":        []any{"TCP"},
					"port":           []any{80, "8000-8080"},
					"domain_suffix":  []any{".Example.COM."},
					"domain_keyword": "track",
				},
			},
			map[string]any{
				"outbound": "s5-up",
				"matcher": map[string]any{
					"domain":         "API.Example.NET.",
					"ip_cidr":        []any{"10.0.0.0/8", "2001:db8::/32"},
					"source_ip_cidr": "192.0.2.0/24",
					"source_port":    "1024-65535",
					"protocol":       "vless",
				},
			},
			map[string]any{
				"outbound": "egress-v4",
				"audit":    0,
				"matcher":  map[string]any{},
			},
		},
		"final": "http-up",
	}

	spec1 := &TranslatedInbound{}
	if err := translateRouting(raw, nil, spec1); err != nil {
		t.Fatalf("translateRouting raw failed: %v", err)
	}
	tab1 := routingTabFromSpec(t, spec1)
	spec2 := &TranslatedInbound{}
	if err := translateRouting(raw, nil, spec2); err != nil {
		t.Fatalf("translateRouting raw second run failed: %v", err)
	}
	if tab2 := routingTabFromSpec(t, spec2); tab1 != tab2 {
		t.Fatal("routing.tab is not deterministic")
	}

	wantLines := []string{
		"version\t1",
		"outbound\tegress-v4\tdirect\tdomain_strategy=prefer_ipv4\tsend_through=192.0.2.10",
		"outbound\tdropper\tblock",
		"outbound\ts5-up\tsocks5\tserver=203.0.113.5\tserver_port=1080\tusername=alice\tpassword=p@ss/w0rd!\tsend_through=2001:db8::1",
		"outbound\thttp-up\thttp\tserver=proxy.example.test\tserver_port=8080\tusername=httpuser\tpassword=http&pass=1\ttls=false\tsend_through=192.0.2.11",
		"outbound\tss-classic\tshadowsocks\tserver=198.51.100.2\tserver_port=8388\tmethod=chacha20-ietf-poly1305\tpassword=classic-secret-pw",
		"outbound\tss-2022-single\tshadowsocks\tserver=198.51.100.3\tserver_port=9443\tmethod=2022-blake3-aes-128-gcm\tpassword=" + key16B64,
		"outbound\tss-2022-multi\tshadowsocks\tserver=198.51.100.4\tserver_port=9444\tmethod=2022-blake3-aes-256-gcm\tpassword=" + multiPSK,
		"rule\tdropper\tapp_protocol=bittorrent\tdomain_keyword=track\tdomain_suffix=example.com\tnetwork=tcp\tport=80,8000-8080",
		"rule\ts5-up\tdomain=api.example.net\tip_cidr=10.0.0.0/8,2001:db8::/32\tprotocol=vless\tsource_ip_cidr=192.0.2.0/24\tsource_port=1024-65535",
		"rule\tegress-v4",
		"final\thttp-up",
	}
	want := strings.Join(wantLines, "\n") + "\n"
	if tab1 != want {
		t.Fatal("routing.tab mismatch")
	}

	// 验证所有凭据及其 Basic / URL / Base64 / Hex 编码形式均进入 ExtraSecrets。
	httpBasic := base64.StdEncoding.EncodeToString([]byte("httpuser:http&pass=1"))
	s5Basic := base64.StdEncoding.EncodeToString([]byte("alice:p@ss/w0rd!"))
	mustSecrets := []string{
		"alice", "p@ss/w0rd!", url.QueryEscape("p@ss/w0rd!"), url.PathEscape("p@ss/w0rd!"), "alice:p@ss/w0rd!", s5Basic, "Basic " + s5Basic,
		"httpuser", "http&pass=1", url.QueryEscape("http&pass=1"), "httpuser:http&pass=1", httpBasic, "Basic " + httpBasic,
		"classic-secret-pw", base64.StdEncoding.EncodeToString([]byte("classic-secret-pw")),
		key16B64, base64.RawStdEncoding.EncodeToString(key16), hex.EncodeToString(key16),
		multiPSK, key32aB64, key32bB64, hex.EncodeToString(key32a), hex.EncodeToString(key32b),
	}
	for _, s := range mustSecrets {
		if !slices.Contains(spec1.ExtraSecrets, s) {
			t.Fatal("missing expected secret")
		}
	}
}

func TestTranslateRoutingTypedAndConflict(t *testing.T) {
	key32 := bytesOf(32, 0x55)
	key32B64 := base64.StdEncoding.EncodeToString(key32)
	typed := &core.Routing{
		Outbounds: []core.Outbound{
			{
				Tag:  "relay-ss",
				Type: "shadowsocks",
				Settings: map[string]any{
					"server":      "203.0.113.9",
					"server_port": 9000,
					"method":      "2022-blake3-chacha20-poly1305",
					"password":    key32B64,
				},
			},
		},
		Routes: []core.Route{
			{Matcher: map[string]any{"app_protocol": []string{"tls", "quic"}}, OutboundTag: "relay-ss"},
			{Matcher: nil, OutboundTag: "direct"},
		},
		Final: "direct",
	}

	// 空 raw envelope + typed 不算冲突。
	spec := &TranslatedInbound{}
	if err := translateRouting(map[string]any{"outbounds": []any{}, "routes": []any{}, "final": ""}, typed, spec); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := routingTabFromSpec(t, spec)
	want := strings.Join([]string{
		"version\t1",
		"outbound\trelay-ss\tshadowsocks\tserver=203.0.113.9\tserver_port=9000\tmethod=2022-blake3-chacha20-poly1305\tpassword=" + key32B64,
		"rule\trelay-ss\tapp_protocol=tls,quic",
		"rule\tdirect",
		"final\tdirect",
	}, "\n") + "\n"
	if got != want {
		t.Fatal("typed routing.tab mismatch")
	}

	// raw 与 typed 同时存在有效分流配置时拒绝冲突。
	conflicts := []struct {
		name string
		raw  map[string]any
		rt   *core.Routing
	}{
		{"final_vs_final", map[string]any{"final": "direct"}, &core.Routing{Final: "block"}},
		{"different_final", map[string]any{"final": "direct"}, &core.Routing{Final: "block"}},
		{"raw_outbound_vs_typed_final", map[string]any{"outbounds": []any{map[string]any{"tag": "b", "type": "block"}}}, &core.Routing{Final: "block"}},
		{"raw_route_vs_typed_outbound", map[string]any{"routes": []any{map[string]any{"outbound": "direct"}}}, typed},
	}
	for _, tc := range conflicts {
		t.Run(tc.name, func(t *testing.T) {
			if err := translateRouting(tc.raw, tc.rt, &TranslatedInbound{}); err == nil {
				t.Fatalf("expected conflict error for %s", tc.name)
			}
		})
	}
}

func TestTranslateRoutingRejectsInvalidAndNoSecretLeak(t *testing.T) {
	secret := "SUPER_SECRET_PASSWORD_DO_NOT_LEAK_987654"
	key16 := base64.StdEncoding.EncodeToString(bytesOf(16, 0x42))
	key32 := base64.StdEncoding.EncodeToString(bytesOf(32, 0x77))
	badKey32NoPad := base64.RawStdEncoding.EncodeToString(bytesOf(32, 0x77))

	cases := []struct {
		name    string
		raw     map[string]any
		routing *core.Routing
	}{
		{"raw_final_null", map[string]any{"final": nil}, nil},
		{"raw_outbounds_null", map[string]any{"outbounds": nil}, nil},
		{"raw_routes_null", map[string]any{"routes": nil}, nil},
		{"raw_rule_sets_null", map[string]any{"rule_sets": nil}, nil},
		{"raw_rule_sets_nonempty_arr", map[string]any{"rule_sets": []any{"geoip-cn"}}, nil},
		{"raw_rule_sets_nonempty_obj", map[string]any{"rule_sets": map[string]any{"cn": map[string]any{}}}, nil},
		{"typed_rule_sets_nonempty", nil, &core.Routing{RuleSets: map[string]*route.RuleSet{"cn": {}}}},
		{"reserved_tag_direct", map[string]any{"outbounds": []any{map[string]any{"tag": "direct", "type": "block"}}}, nil},
		{"reserved_tag_block_case", map[string]any{"outbounds": []any{map[string]any{"tag": "Block", "type": "block"}}}, nil},
		{"dup_tag", map[string]any{"outbounds": []any{map[string]any{"tag": "a", "type": "block"}, map[string]any{"tag": "a", "type": "direct"}}}, nil},
		{"bad_tag_comma", map[string]any{"outbounds": []any{map[string]any{"tag": "a,b", "type": "block"}}}, nil},
		{"bad_tag_tab", map[string]any{"outbounds": []any{map[string]any{"tag": "a\tb", "type": "block"}}}, nil},
		{"bad_tag_comment", map[string]any{"outbounds": []any{map[string]any{"tag": "#comment", "type": "block"}}}, nil},
		{"unsupported_outbound_type", map[string]any{"outbounds": []any{map[string]any{"tag": "v", "type": "vless"}}}, nil},
		{"outbound_top_settings_conflict", map[string]any{"outbounds": []any{map[string]any{"tag": "p", "type": "http", "server": "1.1.1.1", "server_port": 8080, "settings": map[string]any{"server": "2.2.2.2"}}}}, nil},
		{"block_extra_field", map[string]any{"outbounds": []any{map[string]any{"tag": "b", "type": "block", "send_through": "192.0.2.1"}}}, nil},
		{"direct_bad_domain_strategy", map[string]any{"outbounds": []any{map[string]any{"tag": "d", "type": "direct", "domain_strategy": "random"}}}, nil},
		{"send_through_unspecified_v4", map[string]any{"outbounds": []any{map[string]any{"tag": "d", "type": "direct", "send_through": "0.0.0.0"}}}, nil},
		{"send_through_unspecified_v6", map[string]any{"outbounds": []any{map[string]any{"tag": "d", "type": "direct", "send_through": "::"}}}, nil},
		{"send_through_multicast", map[string]any{"outbounds": []any{map[string]any{"tag": "d", "type": "direct", "send_through": "224.0.0.1"}}}, nil},
		{"send_through_zone", map[string]any{"outbounds": []any{map[string]any{"tag": "d", "type": "direct", "send_through": "fe80::1%eth0"}}}, nil},
		{"send_through_mapped_unspec", map[string]any{"outbounds": []any{map[string]any{"tag": "d", "type": "direct", "send_through": "::ffff:0.0.0.0"}}}, nil},
		{"send_through_on_ss", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "aes-128-gcm", "password": secret, "send_through": "192.0.2.1"}}}, nil},
		{"http_tls_true", map[string]any{"outbounds": []any{map[string]any{"tag": "h", "type": "http", "server": "1.1.1.1", "server_port": 8080, "tls": true}}}, nil},
		{"http_tls_string", map[string]any{"outbounds": []any{map[string]any{"tag": "h", "type": "http", "server": "1.1.1.1", "server_port": 8080, "tls": "false"}}}, nil},
		{"http_user_colon", map[string]any{"outbounds": []any{map[string]any{"tag": "h", "type": "http", "server": "1.1.1.1", "server_port": 8080, "username": "u:1", "password": secret}}}, nil},
		{"http_password_crlf", map[string]any{"outbounds": []any{map[string]any{"tag": "h", "type": "http", "server": "1.1.1.1", "server_port": 8080, "password": secret + "\r\nX-Injected: 1"}}}, nil},
		{"socks5_password_file", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "socks5", "server": "1.1.1.1", "server_port": 1080, "password_file": "/etc/passwd"}}}, nil},
		{"socks5_cred_too_long", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "socks5", "server": "1.1.1.1", "server_port": 1080, "password": strings.Repeat("A", 256)}}}, nil},
		{"socks5_port_alias_rejected", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "socks5", "server": "1.1.1.1", "port": 1080}}}, nil},
		{"socks5_server_injection", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "socks5", "server": "1.1.1.1\tserver_port=1", "server_port": 1080}}}, nil},
		{"ss_unsupported_aes192", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "aes-192-gcm", "password": secret}}}, nil},
		{"ss_plugin_nonempty", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "aes-128-gcm", "password": secret, "plugin": "v2ray-plugin"}}}, nil},
		{"ss_tls_true", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "aes-128-gcm", "password": secret, "tls": true}}}, nil},
		{"ss_method_cipher_conflict", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "aes-128-gcm", "cipher": "aes-256-gcm", "password": secret}}}, nil},
		{"ss2022_chacha_multi_rejected", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "2022-blake3-chacha20-poly1305", "password": key32 + ":" + key32}}}, nil},
		{"ss2022_unpadded_rejected", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "2022-blake3-aes-256-gcm", "password": badKey32NoPad}}}, nil},
		{"ss2022_wrong_len", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "2022-blake3-aes-256-gcm", "password": key16}}}, nil},
		{"ss2022_newline_injected", map[string]any{"outbounds": []any{map[string]any{"tag": "s", "type": "ss", "server": "1.1.1.1", "server_port": 8388, "method": "2022-blake3-aes-128-gcm", "password": key16 + "\n"}}}, nil},
		{"route_unknown_outbound", map[string]any{"routes": []any{map[string]any{"outbound": "ghost"}}}, nil},
		{"route_audit_nonzero", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "audit": 1}}}, nil},
		{"route_matcher_null", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": nil}}}, nil},
		{"route_matcher_rule_set", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": map[string]any{"rule_set": "cn"}}}}, nil},
		{"route_matcher_regex", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": map[string]any{"domain_regex": ".*"}}}}, nil},
		{"route_matcher_chain_code", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": map[string]any{"chain_code": 1}}}}, nil},
		{"route_matcher_empty_slice", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": map[string]any{"domain": []any{}}}}}, nil},
		{"route_matcher_bad_app_proto", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": map[string]any{"app_protocol": "ssh"}}}}, nil},
		{"route_matcher_bad_cidr", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": map[string]any{"ip_cidr": "10.0.0.0/08"}}}}, nil},
		{"route_matcher_bad_port_range", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": map[string]any{"port": "9000-8000"}}}}, nil},
		{"route_matcher_comma_injection", map[string]any{"routes": []any{map[string]any{"outbound": "direct", "matcher": map[string]any{"domain": "a.com\trule=block"}}}}, nil},
		{"final_unknown", map[string]any{"final": "missing"}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := translateRouting(tc.raw, tc.routing, &TranslatedInbound{})
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			msg := err.Error()
			for _, sensitive := range []string{secret, key16, key32, badKey32NoPad, "AAAA"} {
				if strings.Contains(msg, sensitive) {
					t.Fatal("error leaked secret")
				}
			}
		})
	}
}

func TestTranslateRoutingDuplicateSecretFileRejected(t *testing.T) {
	spec := &TranslatedInbound{SecretFiles: []SecretFile{{Flag: "--routing-file", Name: "routing.tab", Content: []byte("version\t1\n")}}}
	if err := translateRouting(map[string]any{"final": "block"}, nil, spec); err == nil {
		t.Fatal("expected duplicate routing file error")
	}
}

func bytesOf(n int, fill byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = fill + byte(i)
	}
	return b
}

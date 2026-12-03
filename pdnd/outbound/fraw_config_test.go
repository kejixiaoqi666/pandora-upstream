package outbound

import (
	"strings"
	"testing"
)

func frawFixtureSettings() map[string]any {
	return map[string]any{
		"endpoint": "https://signal.example.test", "user": "public-user-fixture", "password": "public-password-fixture",
		"candidate_ips": []string{"192.0.2.1", "2001:db8::1"}, "mode": "datachannel", "wire_version": 1,
	}
}

func TestFrawConfigStrict(t *testing.T) {
	if _, _, _, err := parseFrawConfig(frawFixtureSettings()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"http", "endpoint", "http://signal.example.test"},
		{"path", "endpoint", "https://signal.example.test/offer"},
		{"credentials", "endpoint", "https://user:pass@signal.example.test"},
		{"query", "endpoint", "https://signal.example.test?secret=x"},
		{"empty_query", "endpoint", "https://signal.example.test?"},
		{"fragment", "endpoint", "https://signal.example.test#fragment"},
		{"port_zero", "endpoint", "https://signal.example.test:0"},
		{"port_large", "endpoint", "https://signal.example.test:65536"},
		{"empty_port", "endpoint", "https://signal.example.test:"},
		{"signaling", "signaling", "unknown"}, {"signaling_type", "signaling", true},
		{"mode", "mode", "srtp"}, {"version", "wire_version", 2},
		{"fractional_version", "wire_version", 1.5}, {"empty_user", "user", ""},
		{"large_user", "user", strings.Repeat("u", 257)}, {"password_type", "password", true},
		{"pin", "certificate_sha256", "not-hex"}, {"pin_length", "certificate_sha256", "abcd"},
		{"insecure", "insecure", true}, {"no_candidates", "candidate_ips", []string{}},
		{"many_candidates", "candidate_ips", make([]string, 17)},
		{"unspecified", "candidate_ips", []string{"0.0.0.0"}},
		{"multicast", "candidate_ips", []string{"224.0.0.1"}},
		{"link_local", "candidate_ips", []string{"169.254.1.1"}},
		{"zone", "candidate_ips", []string{"fe80::1%fixture"}},
		{"hostname", "candidate_ips", []string{"node.example.test"}},
		{"mapped_unspecified", "candidate_ips", []string{"::ffff:0.0.0.0"}},
		{"mapped_multicast", "candidate_ips", []string{"::ffff:224.0.0.1"}},
		{"mapped_link_local", "candidate_ips", []string{"::ffff:169.254.1.1"}},
		{"duplicate_mapped", "candidate_ips", []string{"192.0.2.1", "::ffff:192.0.2.1"}},
		{"null_signaling", "signaling", nil},
		{"null_pin", "certificate_sha256", nil},
		{"null_name", "server_name", nil},
		{"null_local_candidates", "local_candidate_ips", nil},
		{"empty_local_candidates", "local_candidate_ips", []string{}},
		{"local_hostname", "local_candidate_ips", []string{"fixture.example.test"}},
		{"local_unspecified", "local_candidate_ips", []string{"::ffff:0.0.0.0"}},
		{"local_duplicate", "local_candidate_ips", []string{"192.0.2.1", "::ffff:192.0.2.1"}},
		{"local_multicast", "local_candidate_ips", []string{"224.0.0.1"}},
		{"local_linklocal", "local_candidate_ips", []string{"169.254.1.1"}},
		{"local_zone", "local_candidate_ips", []string{"fe80::1%fixture"}},
		{"local_many", "local_candidate_ips", make([]string, 17)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := frawFixtureSettings()
			settings[tc.key] = tc.value
			if _, _, _, err := parseFrawConfig(settings); err == nil {
				t.Fatal("非法或尚未实现的配置被接受")
			}
		})
	}
}

// 媒体模式只走 SDP 信令（HTTPS/WSS），预共享拒绝。
func TestFrawMediaMode(t *testing.T) {
	for _, signaling := range []string{"https", "websocket"} {
		settings := frawFixtureSettings()
		settings["mode"], settings["signaling"] = "media", signaling
		if _, _, _, err := parseFrawConfig(settings); err != nil {
			t.Fatal(signaling, err)
		}
	}
	settings := frawFixtureSettings()
	settings["mode"], settings["signaling"] = "media", "preshared"
	if _, _, _, err := parseFrawConfig(settings); err == nil {
		t.Fatal("媒体模式接受了预共享信令")
	}
}

func TestFrawRequiresExplicitNetwork(t *testing.T) {
	if _, err := newFraw(Options{Settings: frawFixtureSettings()}); err == nil {
		t.Fatal("未提供受保护的 WebRTC 网络仍构造成功")
	}
}

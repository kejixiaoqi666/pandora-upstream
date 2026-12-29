package v6core

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestTranslateExtraVMess(t *testing.T) {
	fileCert := map[string]any{"cert_mode": "file", "cert_path": "/tmp/c.pem", "key_path": "/tmp/k.pem"}
	wcfg, err := ParseWorkersSpec("auto")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("plain_tcp_and_users", func(t *testing.T) {
		s := &TranslatedInbound{Protocol: "vmess", ListenIP: "0.0.0.0", Port: 10086}
		if err := translateExtra(map[string]any{"network": "tcp", "security": "auto", "alterId": 0}, s); err != nil {
			t.Fatal(err)
		}
		if s.UsersProto != UsersProtoVMess || s.NeedsTLS || s.Network != "tcp" {
			t.Fatal("unexpected spec")
		}
		wantArgs := []string{"--proto", "vmess", "--listen", "0.0.0.0:10086", "--allow-non-loopback"}
		if !slices.Equal(s.Args, wantArgs) {
			t.Fatal("unexpected CLI arguments")
		}
		dec := decideWorkers(s, nil, wcfg, 4)
		if dec.Effective != 1 || dec.FallbackReason != "protocol_unsupported" {
			t.Fatalf("vmess must stay single-worker: %+v", dec)
		}
		data, secrets, err := RenderUsersFile(s, []core.User{{ID: 7, UUID: "550e8400-e29b-41d4-a716-446655440000", DeviceLimit: 2}})
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.Contains(text, "user\t7\tuuid\t550e8400-e29b-41d4-a716-446655440000\n") || !strings.Contains(text, "limit\t7\tdevices\t2\n") {
			t.Fatal("unexpected users.tab records")
		}
		if len(secrets) != 1 || secrets[0] != "550e8400-e29b-41d4-a716-446655440000" {
			t.Fatal("missing redaction credentials")
		}
	})

	t.Run("ws_tls_sni", func(t *testing.T) {
		raw := mergeMap(fileCert, map[string]any{
			"network":     "websocket",
			"tls":         true,
			"sni":         "vm.example.com",
			"ws_settings": map[string]any{"path": "/vm-ws"},
			"alterId":     json.Number("0"),
		})
		s := &TranslatedInbound{Protocol: "vmess", ListenIP: "127.0.0.1", Port: 8443}
		if err := translateExtra(raw, s); err != nil {
			t.Fatal(err)
		}
		if !s.NeedsTLS || argValue(s.Args, "--ws-path") != "/vm-ws" || argValue(s.Args, "--tls13-sni") != "vm.example.com" {
			t.Fatal("unexpected spec")
		}
	})

	t.Run("ws_default_path", func(t *testing.T) {
		s := &TranslatedInbound{Protocol: "vmess", ListenIP: "0.0.0.0", Port: 8080}
		if err := translateExtra(map[string]any{"network": "ws"}, s); err != nil {
			t.Fatal(err)
		}
		if argValue(s.Args, "--ws-path") != "/" {
			t.Fatal("unexpected CLI arguments")
		}
	})

	negCases := []struct {
		name string
		raw  map[string]any
		want string
	}{
		{"reality_rejected", map[string]any{"security": "reality"}, "reality unsupported"},
		{"alterid_nonzero", map[string]any{"alterId": 4}, "alterId unsupported"},
		{"alterid_null", map[string]any{"alterId": nil}, "alterId unsupported"},
		{"tls_false_security_tls", mergeMap(fileCert, map[string]any{"tls": false, "security": "tls"}), "unsupported vmess security"},
		{"cert_without_tls_false", mergeMap(fileCert, map[string]any{"tls": false}), "without tls"},
		{"tls_missing_cert", map[string]any{"tls": true}, "certificate paths"},
		{"unsupported_network", map[string]any{"network": "grpc"}, "network unsupported"},
		{"conflicting_network_transport", map[string]any{"network": "tcp", "transport": "ws"}, "conflicting vmess network"},
		{"security_none", map[string]any{"security": "none"}, "unsupported vmess security"},
		{"security_zero", map[string]any{"security": "zero"}, "unsupported vmess security"},
		{"unsupported_security", map[string]any{"security": "aes-128-cfb"}, "unsupported vmess security"},
		{"ws_path_on_tcp", map[string]any{"network": "tcp", "ws_path": "/x"}, "requires ws network"},
		{"ws_path_injection", map[string]any{"network": "ws", "ws_path": "/ok\r\nX-Inject: 1"}, "invalid characters"},
		{"ws_path_no_slash", map[string]any{"network": "ws", "ws_path": "bad"}, "invalid ws_path"},
		{"ws_path_conflict", map[string]any{"network": "ws", "ws_path": "/a", "path": "/b"}, "conflicting ws_path"},
		{"ws_settings_unknown_field", map[string]any{"network": "ws", "ws_settings": map[string]any{"path": "/a", "headers": map[string]any{"Host": "x"}}}, "unsupported ws_settings field"},
		{"sni_injection", mergeMap(fileCert, map[string]any{"tls": true, "sni": "a.com\n"}), "invalid sni"},
		{"unknown_field", map[string]any{"host": "a.com"}, "unsupported field"},
	}
	for _, tc := range negCases {
		t.Run("neg_"+tc.name, func(t *testing.T) {
			s := &TranslatedInbound{Protocol: "vmess", ListenIP: "0.0.0.0", Port: 8443}
			err := translateExtra(tc.raw, s)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected rejection matching %q", tc.want)
			}
		})
	}
}

func TestTranslateExtraShadowTLS(t *testing.T) {
	raw16 := []byte("0123456789abcdef")
	canon16 := base64.StdEncoding.EncodeToString(raw16)
	raw32 := []byte("0123456789abcdef0123456789abcdef")
	canon32 := base64.StdEncoding.EncodeToString(raw32)
	outerPW := "super-secret-stls-password"
	wcfg, err := ParseWorkersSpec("auto")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("ss2022_aes128_wrap", func(t *testing.T) {
		nonCanon16 := base64.StdEncoding.EncodeToString(make([]byte, 16))[:21] + "B=="
		canonZero16 := base64.StdEncoding.EncodeToString(make([]byte, 16))
		s := &TranslatedInbound{Protocol: "shadowtls", ListenIP: "0.0.0.0", Port: 443}
		err := translateExtra(map[string]any{
			"version":    3,
			"password":   outerPW,
			"server":     "decoy.example.com",
			"method":     "2022-blake3-aes-128-gcm",
			"server_psk": nonCanon16,
		}, s)
		if err != nil {
			t.Fatal(err)
		}
		if s.Protocol != "shadowtls" || s.UsersProto != UsersProtoSS2022AES || s.SS2022KeyLen != 16 || s.SS2022ServerB64 != canonZero16 {
			t.Fatal("unexpected spec")
		}
		if argValue(s.Args, "--proto") != "ss2022" || argValue(s.Args, "--ss-method") != "2022-blake3-aes-128-gcm" || argValue(s.Args, "--shadowtls-handshake") != "decoy.example.com:443" {
			t.Fatal("unexpected args")
		}
		if containsArg(s.Args, "--udp") || containsArg(s.Args, outerPW) || containsArg(s.Args, nonCanon16) {
			t.Fatal("secret or udp leaked into args")
		}
		if len(s.SecretFiles) != 1 || s.SecretFiles[0].Flag != "--shadowtls-password-file" || s.SecretFiles[0].Name != "shadowtls.key" || string(s.SecretFiles[0].Content) != outerPW {
			t.Fatal("unexpected secret files")
		}
		if !slices.Contains(s.ExtraSecrets, outerPW) || !slices.Contains(s.ExtraSecrets, nonCanon16) {
			t.Fatal("missing extra secrets")
		}
		dec := decideWorkers(s, nil, wcfg, 4)
		if dec.Effective != 1 || dec.FallbackReason != "protocol_unsupported" {
			t.Fatalf("shadowtls must stay single-worker: %+v", dec)
		}
		// users.tab 走 SS2022AES 格式，含 server\tpsk 与派生用户 PSK。
		u := core.User{ID: 3, UUID: "550e8400-e29b-41d4-a716-446655440000"}
		data, secrets, err := RenderUsersFile(s, []core.User{u})
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte("pandora/ss2022/user-psk/v1\x00" + strings.ToLower(u.UUID)))
		wantUserPSK := base64.StdEncoding.EncodeToString(sum[:16])
		text := string(data)
		if !strings.Contains(text, "server\tpsk\t"+canonZero16+"\n") || !strings.Contains(text, "user\t3\tpsk\t"+wantUserPSK+"\n") {
			t.Fatal("unexpected users.tab records")
		}
		if !slices.Contains(secrets, canonZero16) || !slices.Contains(secrets, wantUserPSK) {
			t.Fatal("missing redaction credentials")
		}
	})

	t.Run("ss2022_aes256_ipv6_handshake", func(t *testing.T) {
		s := &TranslatedInbound{Protocol: "shadowtls", ListenIP: "127.0.0.1", Port: 8443}
		err := translateExtra(map[string]any{
			"password":         outerPW,
			"handshake_server": "[2001:db8::1]:8443",
			"cipher":           "2022-blake3-aes-256-gcm",
			"ss_password":      canon32,
			"strict":           true,
			"wildcard_sni":     "off",
		}, s)
		if err != nil {
			t.Fatal(err)
		}
		if s.SS2022KeyLen != 32 || argValue(s.Args, "--shadowtls-handshake") != "[2001:db8::1]:8443" {
			t.Fatal("unexpected spec")
		}
	})

	// 校验错误消息绝不泄漏口令或内层密钥。
	negCases := []struct {
		name string
		raw  map[string]any
		want string
	}{
		{"version_2", map[string]any{"version": 2, "password": outerPW, "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "version 3 only"},
		{"strict_false", map[string]any{"strict": false, "password": outerPW, "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "strict mode"},
		{"wildcard_sni_authed", map[string]any{"wildcard_sni": "authed", "password": outerPW, "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "wildcard_sni unsupported"},
		{"pw_newline", map[string]any{"password": outerPW + "\n", "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "invalid shadowtls password"},
		{"pw_nul", map[string]any{"password": outerPW + "\x00", "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "invalid shadowtls password"},
		{"pw_too_long", map[string]any{"password": strings.Repeat("a", 4097), "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "invalid shadowtls password"},
		{"handshake_flag_smuggle", map[string]any{"password": outerPW, "server": "-bad:443", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "invalid shadowtls handshake server"},
		{"handshake_crlf", map[string]any{"password": outerPW, "server": "d.example:443\r\n", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "invalid shadowtls handshake server"},
		{"handshake_port_zero", map[string]any{"password": outerPW, "server": "d.example:0", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "invalid shadowtls handshake port"},
		{"handshake_missing", map[string]any{"password": outerPW, "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "handshake server is required"},
		{"classic_ss_rejected", map[string]any{"password": outerPW, "server": "d.example", "method": "aes-128-gcm", "server_psk": canon16}, "ss2022 aes method"},
		{"chacha20_ss2022_rejected", map[string]any{"password": outerPW, "server": "d.example", "method": "2022-blake3-chacha20-poly1305", "server_psk": canon32}, "ss2022 aes method"},
		{"inner_psk_missing", map[string]any{"password": outerPW, "server": "d.example", "method": "2022-blake3-aes-128-gcm"}, "invalid shadowtls inner ss2022 key"},
		{"inner_psk_injection", map[string]any{"password": outerPW, "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16 + "\n"}, "invalid shadowtls inner ss2022 key"},
		{"inner_psk_wrong_len", map[string]any{"password": outerPW, "server": "d.example", "method": "2022-blake3-aes-256-gcm", "server_psk": canon16}, "invalid shadowtls inner ss2022 key"},
		{"udp_network_rejected", map[string]any{"network": "udp", "password": outerPW, "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "network unsupported"},
		{"cert_rejected", map[string]any{"cert_path": "/tmp/c", "password": outerPW, "server": "d.example", "method": "2022-blake3-aes-128-gcm", "server_psk": canon16}, "certificate fields unsupported"},
	}
	for _, tc := range negCases {
		t.Run("neg_"+tc.name, func(t *testing.T) {
			s := &TranslatedInbound{Protocol: "shadowtls", ListenIP: "0.0.0.0", Port: 443}
			err := translateExtra(tc.raw, s)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected rejection matching %q", tc.want)
			}
			if strings.Contains(err.Error(), outerPW) || strings.Contains(err.Error(), canon16) || strings.Contains(err.Error(), canon32) {
				t.Fatal("secret leaked in error")
			}
		})
	}
}

func TestTranslateExtraSOCKSAndHTTP(t *testing.T) {
	wcfg, err := ParseWorkersSpec("auto")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		proto    string
		cliProto string
		up       UsersProto
	}{
		{"socks", "socks5", UsersProtoSOCKS},
		{"http", "http-connect", UsersProtoHTTP},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			s := &TranslatedInbound{Protocol: tc.proto, ListenIP: "127.0.0.1", Port: 1080}
			if err := translateExtra(map[string]any{"network": "tcp", "security": "none", "tls": false}, s); err != nil {
				t.Fatal(err)
			}
			if s.UsersProto != tc.up || s.NeedsTLS || argValue(s.Args, "--proto") != tc.cliProto {
				t.Fatal("unexpected spec")
			}
			dec := decideWorkers(s, nil, wcfg, 4)
			if dec.Effective != 4 || !dec.PinWorkers || dec.FallbackReason != "" {
				t.Fatalf("%s should support multi-worker: %+v", tc.proto, dec)
			}
			data, secrets, err := RenderUsersFile(s, []core.User{{ID: 5, UUID: "user-uuid-5"}})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "user\t5\tpassword\tuser-uuid-5:user-uuid-5\n") {
				t.Fatal("unexpected users.tab records")
			}
			if !slices.Contains(secrets, "user-uuid-5") || !slices.Contains(secrets, "user-uuid-5:user-uuid-5") {
				t.Fatal("missing redaction credentials")
			}
			if _, _, err := RenderUsersFile(s, []core.User{{ID: 6, UUID: "bad:colon"}}); err == nil {
				t.Fatal("colon in proxy credential must be rejected")
			}
			for _, bad := range []map[string]any{
				{"network": "udp"},
				{"tls": true},
				{"security": "tls"},
				{"cert_path": "/tmp/c"},
				{"unknown": 1},
			} {
				bs := &TranslatedInbound{Protocol: tc.proto, ListenIP: "127.0.0.1", Port: 1080}
				if err := translateExtra(bad, bs); err == nil {
					t.Fatal("invalid input accepted")
				}
			}
		})
	}
}

func TestTranslateClassicSSAES128GCM(t *testing.T) {
	wcfg, err := ParseWorkersSpec("auto")
	if err != nil {
		t.Fatal(err)
	}
	s := &TranslatedInbound{Protocol: "shadowsocks", ListenIP: "0.0.0.0", Port: 8388}
	if err := translateClassicSS(map[string]any{"method": "aes-128-gcm", "password": "secret-classic-pw"}, s); err != nil {
		t.Fatal(err)
	}
	if s.Protocol != "shadowsocks" || s.UsersProto != UsersProtoSSClassicAES128 || s.SS2022Method != "" || s.Network != "tcp" {
		t.Fatal("unexpected spec")
	}
	wantArgs := []string{"--proto", "ss2022", "--ss-method", "aes-128-gcm", "--udp", "--listen", "0.0.0.0:8388", "--allow-non-loopback"}
	if !slices.Equal(s.Args, wantArgs) {
		t.Fatal("unexpected CLI arguments")
	}
	if containsArg(s.Args, "secret-classic-pw") || !slices.Contains(s.ExtraSecrets, "secret-classic-pw") {
		t.Fatal("password must stay in ExtraSecrets only")
	}
	dec := decideWorkers(s, nil, wcfg, 4)
	if dec.Effective != 1 || dec.FallbackReason != "ss_classic_single_worker" {
		t.Fatalf("classic ss must stay single-worker: %+v", dec)
	}
	// 无 --udp 时也必须强制单核。
	noUDP := &TranslatedInbound{Protocol: "shadowsocks", UsersProto: UsersProtoSSClassicAES128, Args: []string{"--proto", "ss2022", "--ss-method", "aes-128-gcm"}}
	if d2 := decideWorkers(noUDP, nil, wcfg, 4); d2.Effective != 1 || d2.FallbackReason != "ss_classic_single_worker" {
		t.Fatalf("classic ss without --udp must stay single-worker: %+v", d2)
	}
	// ss2022 包装 shadowtls 也必须强制单核。
	stlsSS := &TranslatedInbound{Protocol: "shadowsocks", UsersProto: UsersProtoSS2022AES, SS2022Method: "2022-blake3-aes-128-gcm", Args: []string{"--proto", "ss2022", "--ss-method", "2022-blake3-aes-128-gcm"}, SecretFiles: []SecretFile{{Flag: "--shadowtls-password-file", Name: "shadowtls.key", Content: []byte("pw")}}}
	if d3 := decideWorkers(stlsSS, nil, wcfg, 4); d3.Effective != 1 || d3.FallbackReason != "protocol_unsupported" {
		t.Fatalf("shadowtls-wrapped ss2022 must stay single-worker: %+v", d3)
	}

	data, secrets, err := RenderUsersFile(s, []core.User{{ID: 11, UUID: "classic-user-11"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "user\t11\tpassword\tclassic-user-11\n") || !slices.Contains(secrets, "classic-user-11") {
		t.Fatal("unexpected users.tab records")
	}

	for _, tc := range []struct {
		name string
		raw  map[string]any
		want string
	}{
		{"wrong_method", map[string]any{"method": "aes-192-gcm"}, "unsupported classic shadowsocks method"},
		{"conflict", map[string]any{"method": "aes-128-gcm", "cipher": "aes-256-gcm"}, "conflicting"},
		{"pw_newline", map[string]any{"method": "aes-128-gcm", "password": "a\nb"}, "invalid shadowsocks password"},
		{"pw_tab", map[string]any{"method": "aes-128-gcm", "password": "a\tb"}, "invalid shadowsocks password"},
		{"pw_nul", map[string]any{"method": "aes-128-gcm", "password": "a\x00b"}, "invalid shadowsocks password"},
		{"unknown", map[string]any{"method": "aes-128-gcm", "plugin": "obfs"}, "unsupported field"},
		{"cert", map[string]any{"method": "aes-128-gcm", "cert_path": "/tmp/c"}, "certificate fields unsupported"},
	} {
		t.Run("neg_"+tc.name, func(t *testing.T) {
			bs := &TranslatedInbound{Protocol: "shadowsocks", ListenIP: "0.0.0.0", Port: 8388}
			err := translateClassicSS(tc.raw, bs)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected rejection matching %q", tc.want)
			}
			if strings.Contains(err.Error(), "a\nb") || strings.Contains(err.Error(), "a\tb") || strings.Contains(err.Error(), "a\x00b") {
				t.Fatal("secret leaked in error")
			}
		})
	}
}

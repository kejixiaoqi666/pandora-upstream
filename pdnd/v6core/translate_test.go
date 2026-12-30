package v6core

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestTranslateVLESSReality(t *testing.T) {
	cfg := &core.InboundConfig{Protocol: "vless", Port: 443, Raw: map[string]any{"security": "reality", "dest": "example.com:443", "server_names": []any{"example.com"}, "private_key": strings.Repeat("ab", 32), "short_ids": []any{"abcd"}, "flow": "xtls-rprx-vision"}}
	got, err := TranslateInbound(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.ListenIP != "0.0.0.0" || got.UsersProto != UsersProtoVLESS || len(got.SecretFiles) != 1 {
		t.Fatalf("unexpected translation: %#v", got)
	}
	if string(got.SecretFiles[0].Content) != strings.Repeat("ab", 32) {
		t.Fatal("reality key was not preserved in secret file content")
	}
	for _, a := range got.Args {
		if a == strings.Repeat("ab", 32) {
			t.Fatal("private key leaked into argv")
		}
	}
}

func TestTranslateRejectsIPv6AndUnknown(t *testing.T) {
	cfg := &core.InboundConfig{Protocol: "mieru", Listen: "::1", Port: 1, Raw: map[string]any{"foo_bar": true}}
	if _, err := TranslateInbound(cfg, nil); err == nil {
		t.Fatal("expected IPv6 rejection")
	}
	cfg.Listen = "127.0.0.1"
	if _, err := TranslateInbound(cfg, nil); err == nil || !strings.Contains(err.Error(), "unsupported field") {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestTranslateSS2022(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 16)))
	got, err := TranslateInbound(&core.InboundConfig{Protocol: "shadowsocks", Port: 8388, Raw: map[string]any{"method": "2022-blake3-aes-128-gcm", "password": key}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.UsersProto != UsersProtoSS2022AES || got.SS2022KeyLen != 16 {
		t.Fatalf("unexpected %#v", got)
	}
	data, _, err := RenderUsersFile(got, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "server\tpsk\t"+key) {
		t.Fatal("missing server key")
	}
}

func TestTranslateRemainingProtocols(t *testing.T) {
	cases := []struct {
		name    string
		raw     map[string]any
		network string
	}{
		{"anytls", map[string]any{"network": "tcp", "tls": true, "cert_path": "/tmp/c", "key_path": "/tmp/k"}, "tcp"},
		{"hysteria2", map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k"}, "udp"},
		{"tuic", map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k", "congestion_control": "new_reno"}, "udp"},
		{"hy3", map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k", "hy3_mode": "turbo", "hy3_caps": "fec,tcp-fallback", "obfs": map[string]any{"type": "obfs2", "password": "obfspw"}}, "udp"},
		{"fless", map[string]any{"security": "reality", "wire_version": 1, "network": "tcp", "carrier": "direct", "dest": "example:443", "server_names": []any{"example.com"}, "private_key": strings.Repeat("01", 32)}, "tcp"},
		{"fraw", map[string]any{"wire_version": 1, "mode": "datachannel", "tls": true, "network": "tcp", "cert_path": "/tmp/c", "key_path": "/tmp/k"}, "tcp"},
		{"naive", map[string]any{"network": "tcp", "tls": true, "security": "none", "cert_path": "/tmp/c", "key_path": "/tmp/k"}, "tcp"},
		{"mieru", map[string]any{"transport": "UDP"}, "udp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := TranslateInbound(&core.InboundConfig{Protocol: tc.name, Port: 443, Raw: tc.raw}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Network != tc.network {
				t.Fatalf("network %q", got.Network)
			}
		})
	}
}

func TestTranslateTUICALPN(t *testing.T) {
	base := map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k"}
	for _, tc := range []struct {
		name string
		raw  map[string]any
		want string
	}{
		{name: "default", raw: base, want: "h3"},
		{name: "single", raw: map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k", "alpn": []string{" h3 "}}, want: "h3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := TranslateInbound(&core.InboundConfig{Protocol: "tuic", Port: 443, Raw: tc.raw}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if value := argValue(got.Args, "--alpn"); value != tc.want {
				t.Fatalf("alpn=%q args=%v", value, got.Args)
			}
		})
	}
	bad := map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k", "alpn": []any{"h3", "hq-29"}}
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "tuic", Port: 443, Raw: bad}, nil); err == nil {
		t.Fatal("multiple ALPN values accepted")
	}
}

func argValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func TestTranslateUseNumberAndStrictProtocolNumbers(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
	}{
		{"vless", map[string]any{"security": "reality", "dest": "example.com:443", "server_names": []any{"example.com"}, "private_key": strings.Repeat("ab", 32)}},
		{"anytls", map[string]any{"network": "tcp", "tls": true, "cert_path": "/tmp/c", "key_path": "/tmp/k"}},
		{"mieru", map[string]any{"transport": "tcp"}},
		{"shadowsocks", map[string]any{"method": "2022-blake3-aes-128-gcm", "password": base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 16)))}},
		{"hysteria2", map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k"}},
		{"tuic", map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k", "congestion_control": "new_reno"}},
		{"hy3", map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k", "hy3_caps": "fec,tcp-fallback"}},
		{"fless", map[string]any{"security": "reality", "wire_version": 1, "carrier": "direct", "dest": "example.com:443", "server_names": []any{"example.com"}, "private_key": strings.Repeat("01", 32)}},
		{"fraw", map[string]any{"wire_version": 1, "mode": "datachannel", "tls": true, "cert_path": "/tmp/c", "key_path": "/tmp/k"}},
		{"naive", map[string]any{"tls": true, "cert_path": "/tmp/c", "key_path": "/tmp/k"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.UseNumber()
			var raw map[string]any
			if err := dec.Decode(&raw); err != nil {
				t.Fatal(err)
			}
			if _, err := TranslateInbound(&core.InboundConfig{Protocol: tc.name, Port: 443, Raw: raw}, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	vless := cases[0].raw
	vless["xver"] = json.Number("1")
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "vless", Port: 443, Raw: vless}, nil); err == nil {
		t.Fatal("json.Number xver=1 accepted")
	}
}

func TestTranslateHY3TCPFallbackCapability(t *testing.T) {
	base := map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k"}
	good := map[string]any{}
	for k, v := range base {
		good[k] = v
	}
	good["hy3_caps"] = "fec,tcp-fallback"
	translated, err := TranslateInbound(&core.InboundConfig{Protocol: "hy3", Port: 443, Raw: good}, nil)
	if err != nil || !containsArg(translated.Args, "--hy3-tcp-fallback") {
		t.Fatalf("translated=%v err=%v", translated, err)
	}
	bad := map[string]any{}
	for k, v := range base {
		bad[k] = v
	}
	bad["hy3_caps"] = "tcp_fallback"
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "hy3", Port: 443, Raw: bad}, nil); err == nil {
		t.Fatal("underscore capability accepted")
	}
}

func TestTranslateHY3CapabilityDependencies(t *testing.T) {
	base := map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k"}
	portpool := map[string]any{}
	for k, v := range base {
		portpool[k] = v
	}
	portpool["hy3_caps"] = []string{" PortPool "}
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "hy3", Port: 443, Raw: portpool}, nil); err == nil {
		t.Fatal("portpool without hop_ports accepted")
	}
	portpool["hop_ports"] = "2000-2010"
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "hy3", Port: 443, Raw: portpool}, nil); err != nil {
		t.Fatal(err)
	}
	obfs2 := map[string]any{}
	for k, v := range base {
		obfs2[k] = v
	}
	obfs2["hy3_caps"] = []any{" OBFS2 "}
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "hy3", Port: 443, Raw: obfs2}, nil); err == nil {
		t.Fatal("obfs2 without obfs accepted")
	}
	obfs2["obfs"] = map[string]any{"type": " OBFS2 ", "password": "secret"}
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "hy3", Port: 443, Raw: obfs2}, nil); err != nil {
		t.Fatal(err)
	}
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func TestPartitionUsers(t *testing.T) {
	p := PartitionUsers([]core.User{
		{ID: 2, UUID: "ok", SpeedLimit: 100, ConnLimit: 2},
		{ID: 1, UUID: "good"},
		{ID: 3, UUID: "bad\n"},
		{ID: 4, UUID: "neg", SpeedLimit: -1, ConnLimit: -2},
	})
	if len(p.Accepted) != 2 || p.Accepted[0].ID != 1 || p.Accepted[1].ID != 2 || len(p.Rejected) != 2 {
		t.Fatalf("partition %#v", p)
	}
	if p.Rejected[0].UID != 3 || p.Rejected[1].UID != 4 {
		t.Fatalf("rejected %#v", p.Rejected)
	}
	if !strings.Contains(p.Rejected[1].Reason, "speed_limit_negative") || !strings.Contains(p.Rejected[1].Reason, "conn_limit_negative") {
		t.Fatalf("reason %#v", p.Rejected)
	}
}

func TestPartitionUsersRejectsInvalidIDAndDeviceLimit(t *testing.T) {
	users := []core.User{{ID: 0, UUID: "zero"}}
	wantRejected := 1
	// 仅在 64 位平台上 int 字段可能超过 uint32 上限。
	if ^uint(0) > uint(^uint32(0)) {
		huge := uint64(^uint32(0)) + 1
		users = append(users,
			core.User{ID: 2, UUID: "huge-dev", DeviceLimit: int(huge)},
			core.User{ID: 3, UUID: "huge-speed", SpeedLimit: int(huge)},
			core.User{ID: 4, UUID: "huge-conn", ConnLimit: int(huge)},
		)
		wantRejected = 4
	}
	part := PartitionUsers(users)
	if len(part.Accepted) != 0 || len(part.Rejected) != wantRejected {
		t.Fatalf("partition=%#v", part)
	}
	if ^uint(0) > uint(^uint32(0)) {
		if !strings.Contains(part.Rejected[1].Reason, "device_limit_too_large") ||
			!strings.Contains(part.Rejected[2].Reason, "speed_limit_too_large") ||
			!strings.Contains(part.Rejected[3].Reason, "conn_limit_too_large") {
			t.Fatalf("unexpected reasons: %#v", part.Rejected)
		}
	}
	if _, _, err := RenderUsersFile(&TranslatedInbound{UsersProto: UsersProtoVLESS}, []core.User{{ID: 0, UUID: "zero"}}); err == nil {
		t.Fatal("zero user ID accepted")
	}
	if _, _, err := RenderUsersFile(&TranslatedInbound{UsersProto: UsersProtoVLESS}, []core.User{{ID: 1, UUID: "u1", SpeedLimit: -1}}); err == nil {
		t.Fatal("negative speed limit accepted")
	}
	if _, _, err := RenderUsersFile(&TranslatedInbound{UsersProto: UsersProtoVLESS}, []core.User{{ID: 1, UUID: "u1", ConnLimit: -1}}); err == nil {
		t.Fatal("negative conn limit accepted")
	}
}

func TestRenderUsersDeterministicAndLimit(t *testing.T) {
	s := &TranslatedInbound{UsersProto: UsersProtoNaive}
	users := []core.User{
		{ID: 2, UUID: "bbbb", SpeedLimit: 0, ConnLimit: 0},
		{ID: 1, UUID: "aaaa", DeviceLimit: 2, SpeedLimit: 1024, ConnLimit: 8},
	}
	data, secrets, err := RenderUsersFile(s, users)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	wantTail := "limit\t1\tdevices\t2\nlimit\t1\tspeed_kbps\t1024\nlimit\t1\tconns\t8\n"
	if !strings.Contains(text, "user\t1\tpassword\taaaa:aaaa") || !strings.HasSuffix(text, wantTail) {
		t.Fatalf("file %q", text)
	}
	if strings.Contains(text, "limit\t2\t") {
		t.Fatalf("zero limits should not be rendered: %q", text)
	}
	if len(secrets) != 4 {
		t.Fatalf("secrets %v", secrets)
	}
	if _, _, err := RenderUsersFile(s, []core.User{{ID: 1, UUID: "x"}, {ID: 2, UUID: "X"}}); err == nil {
		t.Fatal("expected duplicate credential rejection")
	}
}

func TestSecretFileAtomicAndRedactor(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteSecretFileAtomic(dir, "secret", []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	if _, err := PrepareSecretFiles(dir, []SecretFile{{Flag: "--x", Name: "other", Content: []byte("z")}}); err != nil {
		t.Fatal(err)
	}
	r := NewRedactor()
	r.SetSecrets([]string{"value", "secret-credential"})
	got := r.Redact("value id=550e8400-e29b-41d4-a716-446655440000 Bearer abc token=secret-credential")
	if strings.Contains(got, "value") || strings.Contains(got, "550e8400") || strings.Contains(got, "secret-credential") {
		t.Fatalf("not redacted: %q", got)
	}
	if filepath.Base(path) != "secret" {
		t.Fatal(path)
	}
}

func TestTranslateFlessListenersAndRawURLKey(t *testing.T) {
	bytes32 := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31}
	key := base64.RawURLEncoding.EncodeToString(bytes32)
	base := map[string]any{"security": "reality", "wire_version": 1, "network": "tcp", "carrier": "ftps", "dest": "example:443", "server_names": []any{"example.com"}, "private_key": key}
	standard, err := TranslateInbound(&core.InboundConfig{Protocol: "fless", Listen: "203.0.113.1", Port: 443, Raw: base}, nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(standard.Args, " ")
	if strings.Count(joined, "--listen") != 1 || strings.Contains(joined, "--fless-listen") {
		t.Fatalf("standard args=%v", standard.Args)
	}
	if string(standard.SecretFiles[0].Content) != hex.EncodeToString(bytes32) || len(standard.ExtraSecrets) == 0 || standard.ExtraSecrets[0] != key {
		t.Fatal("private key normalization or secret tracking failed")
	}
	vless, err := TranslateInbound(&core.InboundConfig{Protocol: "vless", Port: 443, Raw: map[string]any{"security": "reality", "dest": "example:443", "server_names": []any{"example.com"}, "private_key": key}}, nil)
	if err != nil || string(vless.SecretFiles[0].Content) != hex.EncodeToString(bytes32) {
		t.Fatalf("vless raw URL key failed: %v", err)
	}
	asym := map[string]any{}
	for k, v := range base {
		asym[k] = v
	}
	asym["topology"], asym["scope"] = "asymmetric", strings.Repeat("01", 16)
	asym["additional_listeners"] = []map[string]any{{"listen": "203.0.113.2:443", "carrier": "webdav", "dest": base["dest"], "server_names": base["server_names"], "private_key": key, "short_ids": []any{}}, {"listen": "203.0.113.3", "carrier": "direct"}}
	got, err := TranslateInbound(&core.InboundConfig{Protocol: "fless", Listen: "203.0.113.1", Port: 443, Raw: asym}, nil)
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(got.Args, " ")
	for _, want := range []string{"--fless-listen 203.0.113.2:443 --fless-carrier webdav", "--fless-listen 203.0.113.3:443 --fless-carrier direct"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args=%v missing %q", got.Args, want)
		}
	}
	for _, scope := range []string{"zz", strings.Repeat("00", 16)} {
		bad := map[string]any{}
		for k, v := range base {
			bad[k] = v
		}
		bad["topology"], bad["scope"] = "asymmetric", scope
		bad["additional_listeners"] = []map[string]any{{"listen": "203.0.113.2", "carrier": "direct"}}
		if _, err := TranslateInbound(&core.InboundConfig{Protocol: "fless", Port: 443, Raw: bad}, nil); err == nil {
			t.Fatal("invalid scope accepted")
		}
	}
	standardRaw := map[string]any{}
	for k, v := range base {
		standardRaw[k] = v
	}
	standardRaw["scope"] = strings.Repeat("01", 16)
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "fless", Port: 443, Raw: standardRaw}, nil); err == nil {
		t.Fatal("standard scope accepted")
	}
}

func TestTranslateStrictDurationsAndEnvelope(t *testing.T) {
	for _, proto := range []string{"hysteria2", "hy3"} {
		raw := map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k", "hop_interval": "30s", "udp_timeout": "5m", "speed_limit_kbps": 0, "outbounds": []any{}}
		got, err := TranslateInbound(&core.InboundConfig{Protocol: proto, Port: 443, Raw: raw}, nil)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(got.Args, " ")
		if !strings.Contains(joined, "--hy3-hop-interval 30") || !strings.Contains(joined, "--idle-timeout-s 300") {
			t.Fatalf("args=%v", got.Args)
		}
		for key, value := range map[string]any{"bandwidth_cap_mbps": "100", "ignore_client_bandwidth": true} {
			bad := map[string]any{}
			for k, v := range raw {
				bad[k] = v
			}
			bad[key] = value
			if _, err := TranslateInbound(&core.InboundConfig{Protocol: proto, Port: 443, Raw: bad}, nil); err == nil {
				t.Fatalf("%s accepted", key)
			}
		}
		zero := map[string]any{}
		for k, v := range raw {
			zero[k] = v
		}
		zero["up_mbps"], zero["down_mbps"] = 0, 0
		if _, err := TranslateInbound(&core.InboundConfig{Protocol: proto, Port: 443, Raw: zero}, nil); err != nil {
			t.Fatalf("%s rejected zero bandwidth limits: %v", proto, err)
		}
	}
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "tuic", Port: 443, Raw: map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k", "udp_timeout": "5m"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := TranslateInbound(&core.InboundConfig{Protocol: "mieru", Port: 443, Raw: map[string]any{"speed_limit_kbps": 100}}, nil); err == nil {
		t.Fatal("nonzero envelope limit accepted")
	}
}

func TestRenderUsersRejectsDuplicateID(t *testing.T) {
	_, _, err := RenderUsersFile(&TranslatedInbound{UsersProto: UsersProtoVLESS}, []core.User{{ID: 7, UUID: "one"}, {ID: 7, UUID: "two"}})
	if err == nil || !strings.Contains(err.Error(), "duplicate user id") {
		t.Fatalf("err=%v", err)
	}
}

func TestTranslateHYBandwidthParamsAndHash(t *testing.T) {
	clone := func(base map[string]any, extra map[string]any) map[string]any {
		out := make(map[string]any, len(base)+len(extra))
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	for _, proto := range []string{"hysteria2", "hy3"} {
		t.Run(proto, func(t *testing.T) {
			base := map[string]any{"network": "udp", "cert_path": "/tmp/c", "key_path": "/tmp/k"}
			baseSpec, err := TranslateInbound(&core.InboundConfig{Protocol: proto, Port: 443, Raw: base}, nil)
			if err != nil {
				t.Fatalf("base translate failed: %v", err)
			}
			// 合法、边界、单边与非对称值
			validCases := []struct {
				name     string
				extra    map[string]any
				wantUp   string
				wantDown string
				sameBase bool
			}{
				{"zero_both", map[string]any{"up_mbps": 0, "down_mbps": 0}, "", "", true},
				{"zero_json_number", map[string]any{"up_mbps": json.Number("0"), "down_mbps": json.Number("0")}, "", "", true},
				{"ignore_false_with_bw", map[string]any{"ignore_client_bandwidth": false, "up_mbps": 100, "down_mbps": 200}, "100", "200", false},
				{"cap_zero_with_bw", map[string]any{"bandwidth_cap_mbps": 0, "up_mbps": 100}, "100", "", false},
				{"min_positive_up_only", map[string]any{"up_mbps": 1}, "1", "", false},
				{"min_positive_down_only", map[string]any{"down_mbps": 1}, "", "1", false},
				{"up_only_zero_down", map[string]any{"up_mbps": 100, "down_mbps": 0}, "100", "", false},
				{"down_only_zero_up", map[string]any{"up_mbps": 0, "down_mbps": 200}, "", "200", false},
				{"asymmetric", map[string]any{"up_mbps": 50, "down_mbps": 300}, "50", "300", false},
				{"asymmetric_swapped", map[string]any{"up_mbps": 300, "down_mbps": 50}, "300", "50", false},
				{"float_exact_int", map[string]any{"up_mbps": float64(120), "down_mbps": float64(240)}, "120", "240", false},
				{"float32_exact_int", map[string]any{"up_mbps": float32(60), "down_mbps": float32(90)}, "60", "90", false},
				{"json_number_max", map[string]any{"up_mbps": json.Number("100000"), "down_mbps": json.Number("100000")}, "100000", "100000", false},
				{"int64_max", map[string]any{"up_mbps": int64(100000), "down_mbps": int64(1)}, "100000", "1", false},
				{"numeric_strings_follow_rawIntStrict", map[string]any{"up_mbps": "150", "down_mbps": "250"}, "150", "250", false},
			}
			hashes := map[string]string{baseSpec.ConfigHash: "base"}
			for _, tc := range validCases {
				t.Run("valid_"+tc.name, func(t *testing.T) {
					spec, err := TranslateInbound(&core.InboundConfig{Protocol: proto, Port: 443, Raw: clone(base, tc.extra)}, nil)
					if err != nil {
						t.Fatalf("unexpected error: %v", err)
					}
					if gotUp := argValue(spec.Args, "--hy2-up-mbps"); gotUp != tc.wantUp {
						t.Fatalf("--hy2-up-mbps=%q want %q (args=%v)", gotUp, tc.wantUp, spec.Args)
					}
					if gotDown := argValue(spec.Args, "--hy2-down-mbps"); gotDown != tc.wantDown {
						t.Fatalf("--hy2-down-mbps=%q want %q (args=%v)", gotDown, tc.wantDown, spec.Args)
					}
					if tc.wantUp == "" && containsArg(spec.Args, "--hy2-up-mbps") {
						t.Fatalf("unexpected --hy2-up-mbps flag in %v", spec.Args)
					}
					if tc.wantDown == "" && containsArg(spec.Args, "--hy2-down-mbps") {
						t.Fatalf("unexpected --hy2-down-mbps flag in %v", spec.Args)
					}
					if tc.sameBase && spec.ConfigHash != baseSpec.ConfigHash {
						t.Fatalf("zero bandwidth changed ConfigHash: got %s want %s", spec.ConfigHash, baseSpec.ConfigHash)
					}
					if !tc.sameBase && spec.ConfigHash == baseSpec.ConfigHash {
						t.Fatalf("positive bandwidth did not change ConfigHash: %s", spec.ConfigHash)
					}
				})
			}
			// 校验不同带宽配置产生不同 ConfigHash
			for _, hc := range []struct {
				name  string
				extra map[string]any
			}{
				{"up100", map[string]any{"up_mbps": 100}},
				{"down100", map[string]any{"down_mbps": 100}},
				{"up200", map[string]any{"up_mbps": 200}},
				{"up100_down200", map[string]any{"up_mbps": 100, "down_mbps": 200}},
				{"up200_down100", map[string]any{"up_mbps": 200, "down_mbps": 100}},
			} {
				spec, err := TranslateInbound(&core.InboundConfig{Protocol: proto, Port: 443, Raw: clone(base, hc.extra)}, nil)
				if err != nil {
					t.Fatalf("hash case %s failed: %v", hc.name, err)
				}
				if prev, dup := hashes[spec.ConfigHash]; dup {
					t.Fatalf("ConfigHash collision between %s and %s: %s", prev, hc.name, spec.ConfigHash)
				}
				hashes[spec.ConfigHash] = hc.name
			}
			// 非法与 fail-closed 用例
			badCases := []struct {
				name  string
				extra map[string]any
			}{
				{"up_negative", map[string]any{"up_mbps": -1}},
				{"down_negative", map[string]any{"down_mbps": -1}},
				{"up_over_max", map[string]any{"up_mbps": 100001}},
				{"down_over_max", map[string]any{"down_mbps": 100001}},
				{"down_string_text", map[string]any{"down_mbps": "abc"}},
				{"up_float_frac", map[string]any{"up_mbps": 10.5}},
				{"down_float_nan", map[string]any{"down_mbps": math.NaN()}},
				{"up_float_inf", map[string]any{"up_mbps": math.Inf(1)}},
				{"down_float_over_max", map[string]any{"down_mbps": float64(100001)}},
				{"up_float32_frac", map[string]any{"up_mbps": float32(12.5)}},
				{"up_json_decimal", map[string]any{"up_mbps": json.Number("100.0")}},
				{"down_json_sci", map[string]any{"down_mbps": json.Number("1e2")}},
				{"up_json_over_max", map[string]any{"up_mbps": json.Number("100001")}},
				{"down_json_negative", map[string]any{"down_mbps": json.Number("-1")}},
				{"up_bool", map[string]any{"up_mbps": true}},
				{"down_nil", map[string]any{"down_mbps": nil}},
				{"up_slice", map[string]any{"up_mbps": []any{100}}},
				{"down_map", map[string]any{"down_mbps": map[string]any{"v": 100}}},
				{"ignore_client_bw_true", map[string]any{"ignore_client_bandwidth": true}},
				{"ignore_client_bw_with_bw", map[string]any{"ignore_client_bandwidth": true, "up_mbps": 100}},
				{"ignore_client_bw_with_zero", map[string]any{"ignore_client_bandwidth": true, "up_mbps": 0, "down_mbps": 0}},
				{"cap_positive", map[string]any{"bandwidth_cap_mbps": 100}},
				{"cap_negative", map[string]any{"bandwidth_cap_mbps": -1}},
				{"cap_string_positive", map[string]any{"bandwidth_cap_mbps": "100"}},
				{"cap_positive_with_bw", map[string]any{"bandwidth_cap_mbps": 100, "up_mbps": 100}},
			}
			for _, tc := range badCases {
				t.Run("reject_"+tc.name, func(t *testing.T) {
					if _, err := TranslateInbound(&core.InboundConfig{Protocol: proto, Port: 443, Raw: clone(base, tc.extra)}, nil); err == nil {
						t.Fatalf("expected error for %s (%v)", tc.name, tc.extra)
					}
				})
			}
		})
	}
}

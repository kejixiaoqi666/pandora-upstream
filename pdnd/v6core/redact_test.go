package v6core

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestRedactorSecretsAndTokens(t *testing.T) {
	r := NewRedactor()
	aes128PSK := "AbCdEfGhIjKlMnOp+/1234=="
	aes128URLPSK := "AbCdEfGhIjKlMnOp-_1234=="
	rawURL43 := "-a_bCdEfGhIjKlMnOpQrStUvWxYz0123456789+/_-A"
	padded44 := "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789+/01234="
	hex64 := strings.Repeat("a1b2c3d4", 8)
	uuid := "550e8400-e29b-41d4-a716-446655440000"

	r.SetSecrets([]string{"custom-runtime-secret", "short-tok"})
	input := strings.Join([]string{
		"secret_hit=custom-runtime-secret",
		"uuid=" + uuid,
		"auth=Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
		"password=hunter2",
		"token=tok-xyz",
		"psk=" + aes128PSK,
		"url_psk=" + aes128URLPSK,
		"key43=" + rawURL43,
		"key44=" + padded44,
		"hex=" + hex64,
		"obfs=myobfs",
		"status=ok",
	}, " ")
	got := r.Redact(input)
	for _, secret := range []string{
		"custom-runtime-secret",
		uuid,
		"eyJhbGciOiJIUzI1NiJ9.payload.sig",
		"hunter2",
		"tok-xyz",
		aes128PSK,
		aes128URLPSK,
		rawURL43,
		padded44,
		hex64,
		"myobfs",
	} {
		if strings.Contains(got, secret) {
			t.Fatalf("发现未脱敏敏感内容 %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "Bearer <redacted>") {
		t.Fatalf("Bearer 前缀应保留: %s", got)
	}
	if !strings.Contains(got, "status=ok") {
		t.Fatalf("非敏感字段应保留: %s", got)
	}
}

func TestRedactorClientIPMasking(t *testing.T) {
	r := NewRedactor()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "ipv4_plain",
			in:   "client connected from 203.0.113.42 accepted",
			want: "client connected from 203.0.113.0/24 accepted",
		},
		{
			name: "ipv4_with_port",
			in:   "peer=198.51.100.77:54321 reset",
			want: "peer=198.51.100.0/24 reset",
		},
		{
			name: "ipv4_multiple",
			in:   "src=203.0.113.9:1234,dst=192.0.2.88:443",
			want: "src=203.0.113.0/24,dst=192.0.2.0/24",
		},
		{
			name: "ipv6_plain",
			in:   "src=2001:db8:abcd:ef01::9 timeout",
			want: "src=2001:db8:abcd::/48 timeout",
		},
		{
			name: "ipv6_bracketed_with_port",
			in:   "peer=[2001:db8:abcd:ef01::9]:443 closed",
			want: "peer=2001:db8:abcd::/48 closed",
		},
		{
			name: "ipv6_zone_bracketed",
			in:   "peer=[fe80::1234:5678%eth0]:8443",
			want: "peer=fe80::/48",
		},
		{
			name: "ipv6_key_colon_prefix",
			in:   "peer:2001:db8:1234:5678::9 failed",
			want: "peer:2001:db8:1234::/48 failed",
		},
		{
			name: "ipv4_mapped_ipv6",
			in:   "remote=::ffff:203.0.113.42 dropped",
			want: "remote=203.0.113.0/24 dropped",
		},
		{
			name: "ipv4_mapped_ipv6_with_port",
			in:   "remote=[::ffff:198.51.100.19]:443 dropped",
			want: "remote=198.51.100.0/24 dropped",
		},
		{
			name: "ipv4_mapped_ipv6_bare_with_port",
			in:   "remote=::ffff:198.51.100.19:54321 dropped",
			want: "remote=198.51.100.0/24 dropped",
		},
		{
			name: "loopback_preserved",
			in:   "listen=127.0.0.1:443 health=127.0.0.2 v6=[::1]:8080 bare=::1 mapped=::ffff:127.0.0.1",
			want: "listen=127.0.0.1:443 health=127.0.0.2 v6=[::1]:8080 bare=::1 mapped=::ffff:127.0.0.1",
		},
		{
			name: "versions_and_non_ip_preserved",
			in:   "rn_server_bin version=0.1.0 build=1.26.12 tag=v1.2.3.4 time=12:34:56 mac=0a:1b:2c:3d:4e:5f seq=1.2.3.4.5",
			want: "rn_server_bin version=0.1.0 build=1.26.12 tag=v1.2.3.4 time=12:34:56 mac=0a:1b:2c:3d:4e:5f seq=1.2.3.4.5",
		},
		{
			name: "already_masked_idempotent",
			in:   "v4=203.0.113.0/24 v6=2001:db8:abcd::/48",
			want: "v4=203.0.113.0/24 v6=2001:db8:abcd::/48",
		},
		{
			name: "ipv4_with_trailing_colon_non_port",
			in:   "from 203.0.113.42:err",
			want: "from 203.0.113.0/24:err",
		},
		{
			name: "ipv4_invalid_octet_preserved",
			in:   "code=999.0.1.2",
			want: "code=999.0.1.2",
		},
		{
			name: "ipv6_suffix_error_hex_prefix",
			in:   "peer=2001:db8:abcd:ef01::9:error",
			want: "peer=2001:db8:abcd::/48:error",
		},
		{
			name: "ipv6_suffix_expired",
			in:   "peer=2001:db8:abcd:ef01::9:expired",
			want: "peer=2001:db8:abcd::/48:expired",
		},
		{
			name: "ipv6_suffix_eof",
			in:   "peer=2001:db8:abcd:ef01::9:eof",
			want: "peer=2001:db8:abcd::/48:eof",
		},
		{
			name: "ipv6_suffix_failed_and_closed",
			in:   "a=2001:db8:abcd:ef01::9:failed b=2001:db8:abcd:ef01::9:closed c=2001:db8:abcd:ef01::9:aborted",
			want: "a=2001:db8:abcd::/48:failed b=2001:db8:abcd::/48:closed c=2001:db8:abcd::/48:aborted",
		},
		{
			name: "ipv6_suffix_bad_underscore_word",
			in:   "peer=2001:db8:abcd:ef01::9:bad_req",
			want: "peer=2001:db8:abcd::/48:bad_req",
		},
		{
			name: "ipv6_full_8_groups_suffix_error",
			in:   "peer=2001:db8:abcd:ef01:1234:5678:9abc:def0:error",
			want: "peer=2001:db8:abcd::/48:error",
		},
		{
			name: "ipv6_key_prefix_and_suffix_error",
			in:   "peer:2001:db8:abcd:ef01::9:error",
			want: "peer:2001:db8:abcd::/48:error",
		},
		{
			name: "ipv6_pure_hex_tail_bad_masked_whole",
			in:   "peer=2001:db8:abcd:ef01::9:bad",
			want: "peer=2001:db8:abcd::/48",
		},
		{
			name: "ipv6_pure_cafe_not_split",
			in:   "peer=2001:db8:abcd:ef01::cafe",
			want: "peer=2001:db8:abcd::/48",
		},
		{
			name: "ipv6_loopback_with_suffix_preserved",
			in:   "peer=::1:error",
			want: "peer=::1:error",
		},
		{
			name: "ipv6_double_colon_error",
			in:   "peer=2001:db8::error",
			want: "peer=2001:db8::/48:error",
		},
		{
			name: "ipv6_fe80_double_colon_error",
			in:   "peer=fe80::error",
			want: "peer=fe80::/48:error",
		},
		{
			name: "ipv6_double_colon_eof",
			in:   "peer=2001:db8::eof",
			want: "peer=2001:db8::/48:eof",
		},
		{
			name: "ipv6_double_colon_timeout",
			in:   "peer=2001:db8::timeout",
			want: "peer=2001:db8::/48:timeout",
		},
		{
			name: "ipv6_triple_colon_error_no_double_colon_sep",
			in:   "peer=2001:db8:::error",
			want: "peer=2001:db8::/48:error",
		},
		{
			name: "ipv6_double_colon_masked_idempotent",
			in:   "peer=2001:db8::/48",
			want: "peer=2001:db8::/48",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := r.Redact(tc.in)
			if got != tc.want {
				t.Fatalf("Redact(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
			// 验证幂等性：再次脱敏结果完全不变。
			if again := r.Redact(got); again != got {
				t.Fatalf("Redact 非幂等:\n first: %q\nsecond: %q", got, again)
			}
		})
	}
}

func TestStderrParserDebugLineRedactsClientIP(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p := newStderrParser(1, NewRedactor(), logger, nil, nil, nil)
	p.parseLine("warn unknown peer=203.0.113.42:51234 v6=[2001:db8:abcd:ef01::9]:443 ver=0.1.0 loopback=127.0.0.1:8080")
	logged := buf.String()
	for _, leaked := range []string{"203.0.113.42", "51234", "ef01::9"} {
		if strings.Contains(logged, leaked) {
			t.Fatalf("stderr Debug 日志泄露完整地址信息 %q: %s", leaked, logged)
		}
	}
	for _, kept := range []string{"203.0.113.0/24", "2001:db8:abcd::/48", "ver=0.1.0", "127.0.0.1:8080"} {
		if !strings.Contains(logged, kept) {
			t.Fatalf("stderr Debug 日志缺少预期内容 %q: %s", kept, logged)
		}
	}
}

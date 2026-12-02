package base

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestClassifyConnError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"标记优先", fmt.Errorf("wrapped: %w", MarkConnError(ConnErrAuth, io.ErrUnexpectedEOF)), ConnErrAuth},
		{"设备上限", DeviceLimitError("vless"), ConnErrLimit},
		{"上游拨号", MarkConnError(ConnErrUpstream, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}), ConnErrUpstream},
		{"读超时", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, ConnErrTimeout},
		{"context 超时", context.DeadlineExceeded, ConnErrTimeout},
		{"半截断开", fmt.Errorf("header: %w", io.ErrUnexpectedEOF), ConnErrTruncated},
		{"对端 RST", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, ConnErrReset},
		{"TLS 记录头", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, ConnErrTLS},
		{"TLS 文本错误", errors.New("tls: client offered only unsupported versions"), ConnErrTLS},
		{"其余", errors.New("vless version 无效"), ConnErrProtocol},
	}
	for _, tc := range cases {
		if got := ClassifyConnError(tc.err); got != tc.want {
			t.Errorf("%s: classify(%v) = %q, want %q", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestMarkConnErrorKeepsTextAndChain(t *testing.T) {
	inner := errors.New("trojan user proof rejected")
	marked := MarkConnError(ConnErrAuth, inner)
	if marked.Error() != inner.Error() || !errors.Is(marked, inner) {
		t.Fatalf("标记改动了错误文本或断了 errors.Is 链: %v", marked)
	}
	if MarkConnError(ConnErrAuth, nil) != nil {
		t.Fatal("nil 错误被包成了非 nil")
	}
}

func TestSanitizeConnErrorReasonRedactsSecretsAndTargets(t *testing.T) {
	const fakeUUID = "0f3c2a1b-4d5e-4f60-8a9b-c0d1e2f3a4b5"
	// 虚构的长串，运行时拼出来，免得泄露扫描把夹具当成真密钥。
	fakeToken := strings.Repeat("Zm9vYmFy", 4)
	err := fmt.Errorf("connection failed: authentication: unknown user %s; dial tcp 198.51.100.7:443 via [2001:db8::1]:8443 for upstream.example.test:80 key %s",
		fakeUUID, fakeToken)
	got := SanitizeConnErrorReason(err)
	for _, leak := range []string{fakeUUID, "198.51.100.7", "2001:db8", "upstream.example.test", fakeToken} {
		if strings.Contains(got, leak) {
			t.Fatalf("脱敏后仍含 %q: %s", leak, got)
		}
	}
	for _, keep := range []string{"authentication", "unknown user", "dial tcp"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("脱敏把错误骨架 %q 也抹了: %s", keep, got)
		}
	}
	long := SanitizeConnErrorReason(errors.New(strings.Repeat("坏 ", 200) + "\n尾巴"))
	if len(long) > connReasonMaxBytes+len("…") || strings.ContainsAny(long, "\n\r") {
		t.Fatalf("超长或含控制字符的原因没被截断清理: %q", long)
	}
}

func TestMaskRemoteAddr(t *testing.T) {
	cases := []struct {
		addr net.Addr
		want string
	}{
		{&net.TCPAddr{IP: net.ParseIP("203.0.113.77"), Port: 51000}, "203.0.113.0/24"},
		{&net.UDPAddr{IP: net.ParseIP("2001:db8:abcd:12::9"), Port: 443}, "2001:db8:abcd::/48"},
		{&net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.9"), Port: 1}, "192.0.2.0/24"},
		{StringAddr("198.51.100.200:8080"), "198.51.100.0/24"},
		{StringAddr("not-an-address"), ""},
		{nil, ""},
	}
	for _, tc := range cases {
		if got := MaskRemoteAddr(tc.addr); got != tc.want {
			t.Errorf("MaskRemoteAddr(%v) = %q, want %q", tc.addr, got, tc.want)
		}
	}
}

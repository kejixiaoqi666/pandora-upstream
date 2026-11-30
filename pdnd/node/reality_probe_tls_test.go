package node

import (
	"context"
	"crypto/tls"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// fakeTarget 在本机起一个假目标站：tlsCfg 非 nil 时按它握手，否则按 raw 处理连接。
func fakeTarget(t *testing.T, tlsCfg *tls.Config, raw func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				if tlsCfg == nil {
					raw(c)
					return
				}
				defer func() { _ = c.Close() }()
				tc := tls.Server(c, tlsCfg)
				_ = tc.SetDeadline(time.Now().Add(5 * time.Second))
				_ = tc.Handshake()
			}()
		}
	}()
	return ln.Addr().String()
}

func targetTLSConfig(t *testing.T, curves []tls.CurveID, maxVersion uint16, alpn ...string) *tls.Config {
	t.Helper()
	certPath, keyPath, _ := writeTestCertPEM(t, t.TempDir())
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	must(t, err)
	return &tls.Config{Certificates: []tls.Certificate{cert}, CurvePreferences: curves, MaxVersion: maxVersion, NextProtos: alpn}
}

func TestProbeRealityTarget(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	closedAddr := closed.Addr().String()
	_ = closed.Close()

	cases := []struct {
		name string
		addr string
		want RealityProbeResult
	}{
		{
			name: "支持后量子与 h2",
			addr: fakeTarget(t, targetTLSConfig(t, []tls.CurveID{tls.X25519MLKEM768, tls.X25519}, 0, "h2", "http/1.1"), nil),
			want: RealityProbeResult{TLS13: true, HybridOnlyOK: true, SelectedGroup: uint16(tls.X25519MLKEM768), H2: true},
		},
		{
			name: "只支持 X25519",
			addr: fakeTarget(t, targetTLSConfig(t, []tls.CurveID{tls.X25519}, 0, "http/1.1"), nil),
			want: RealityProbeResult{TLS13: true, SelectedGroup: uint16(tls.X25519)},
		},
		{
			name: "只到 TLS 1.2",
			addr: fakeTarget(t, targetTLSConfig(t, nil, tls.VersionTLS12), nil),
			want: RealityProbeResult{ErrorCode: realityErrNotTLS13, SelectedGroup: uint16(tls.X25519)},
		},
		{
			name: "连不上",
			addr: closedAddr,
			want: RealityProbeResult{ErrorCode: realityErrDialFailed},
		},
		{
			name: "不说 TLS",
			addr: fakeTarget(t, nil, func(c net.Conn) {
				_, _ = c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
				_ = c.Close()
			}),
			want: RealityProbeResult{ErrorCode: realityErrTLSFailed},
		},
		{
			name: "只连不说话",
			addr: fakeTarget(t, nil, func(c net.Conn) {
				time.Sleep(2 * time.Second)
				_ = c.Close()
			}),
			want: RealityProbeResult{ErrorCode: realityErrTimeout},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := probeRealityTarget(context.Background(), tc.addr, "target.example", 300*time.Millisecond, nil)
			if got.ErrorCode == "" && got.Handshake <= 0 {
				t.Fatalf("成功时应记耗时: %+v", got)
			}
			got.Handshake = 0
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// 面板配的目标站是本机或内网地址时，自测不建连，按连不上报；对照组（不检查）同一目标能握手成功。
func TestProbeRealityTargetOnlyDialsPublic(t *testing.T) {
	var accepted atomic.Int32
	cfg := targetTLSConfig(t, []tls.CurveID{tls.X25519}, 0, "http/1.1")
	listener := fakeTarget(t, nil, func(c net.Conn) {
		accepted.Add(1)
		defer func() { _ = c.Close() }()
		_ = tls.Server(c, cfg).Handshake()
	})
	got := probeRealityTarget(context.Background(), listener, "target.example", time.Second, core.PublicDialControl)
	if got.ErrorCode != realityErrDialFailed || accepted.Load() != 0 {
		t.Fatalf("回环目标应拒绝建连: %+v，建连 %d 次", got, accepted.Load())
	}
	if got := probeRealityTarget(context.Background(), listener, "target.example", time.Second, nil); got.ErrorCode != "" || accepted.Load() == 0 {
		t.Fatalf("对照组应握手成功: %+v", got)
	}
}

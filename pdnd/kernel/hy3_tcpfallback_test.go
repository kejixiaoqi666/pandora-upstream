package kernel

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

// 显式 tcp_fallback 时 HY3 出站经同端口 TCP 承载 TCP 与 UDP，并叠加 FEC。
func TestHY3ExplicitTCPFallback(t *testing.T) {
	port := freeTCPUDPPort(t)
	startHY3NodeOn(t, port, map[string]any{"hy3_caps": "tcp-fallback,fec"})
	rec := &hy3NetRecorder{inner: outbound.NewDirect("network", "", nil)}
	out, err := outbound.New(outbound.Options{Tag: "fallback", Type: "hy3", Dialer: rec, Settings: map[string]any{
		"server": "127.0.0.1", "server_port": port, "password": hy3TestUser, "insecure": true, "tcp_fallback": true, "caps": "tcp-fallback,fec", "fec_group": 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := out.DialTCP(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, "fallback TCP"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("fallback TCP"))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "fallback TCP" {
		t.Fatal(err)
	}
	pc, err := out.ListenUDP(ctx, M.ParseSocksaddr("127.0.0.1:53"))
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := pc.WriteTo([]byte("fallback UDP"), M.ParseSocksaddr("127.0.0.1:53")); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4096)
	size, _, err := pc.ReadFrom(data)
	if err != nil || string(data[:size]) != "fallback UDP" {
		t.Fatalf("UDP=%q err=%v", data[:size], err)
	}
	if got := rec.used(); slices.Contains(got, "udp") || !slices.Contains(got, "tcp") {
		t.Fatalf("承载=%v，显式 tcp_fallback 应只走 TCP", got)
	}
}

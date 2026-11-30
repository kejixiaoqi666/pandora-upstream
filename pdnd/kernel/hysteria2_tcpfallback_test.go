package kernel

import (
	"bufio"
	"crypto/tls"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
)

// freeTCPUDPPort 找一个 TCP 与 UDP 都空着的端口。
func freeTCPUDPPort(t *testing.T) int {
	t.Helper()
	for i := 0; i < 20; i++ {
		port := freeUDPPort(t)
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err == nil {
			_ = ln.Close()
			return port
		}
	}
	t.Fatal("no free tcp+udp port")
	return 0
}

// UDP 走不通时经同端口的 TCP 回落：认证、TCP、UDP 代理都照常；同一个节点的 UDP 入口不受影响。
func TestHY3TCPFallbackRoundTrip(t *testing.T) {
	port := freeTCPUDPPort(t)
	startHY3NodeOn(t, port, map[string]any{"hy3_caps": "tcp-fallback"})
	viaTCP := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapTCPFallback, TCPFallback: true})
	if !viaTCP.Caps.Has(hy3wire.CapTCPFallback) {
		t.Fatalf("caps=%q", viaTCP.Caps)
	}
	hy3EchoRoundTrip(t, viaTCP)
	viaUDP := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapTCPFallback})
	hy3EchoRoundTrip(t, viaUDP)
}

// 浏览器或扫描器连 TCP 端口：按普通 HTTPS 站点回 404，不暴露别的。
func TestHY3TCPFallbackLooksLikeHTTPS(t *testing.T) {
	port := freeTCPUDPPort(t)
	startHY3NodeOn(t, port, map[string]any{"hy3_caps": "tcp-fallback"})
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}, ForceAttemptHTTP2: true,
	}}
	resp, err := client.Get("https://127.0.0.1:" + strconv.Itoa(port) + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// 只发半截前言的连接在握手限时内被关，不挂着。
	conn, err := tls.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("HY3"))
	_ = conn.SetReadDeadline(time.Now().Add(inboundHandshakeTimeout + 3*time.Second))
	if _, err := bufio.NewReader(conn).ReadByte(); err == nil {
		t.Fatal("半截前言收到了数据")
	}
}

// 没开 tcp-fallback 的节点不听 TCP。
func TestHY3NoTCPWithoutFallback(t *testing.T) {
	port := freeTCPUDPPort(t)
	startHY3NodeOn(t, port, map[string]any{})
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second); err == nil {
		_ = conn.Close()
		t.Fatal("没开 tcp-fallback 却在听 TCP")
	}
}

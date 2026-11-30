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

// TCP 回落入口认证前同一来源至多 16 条，再来一条就踢掉这个来源最老的；别的来源照常握手。
// 认证成功的连接挪出认证前名册：同源再开 16 条空连接也挤不掉它。原来满了拒新，不带凭据的人能把入口锁死。
func TestHY3TCPFallbackPerSourceCap(t *testing.T) {
	port := freeTCPUDPPort(t)
	startHY3NodeOn(t, port, map[string]any{"hy3_caps": "tcp-fallback"})
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	dial := func(source string) net.Conn {
		t.Helper()
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(source)}, Timeout: time.Second}
		conn, err := d.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	handshakes := func(conn net.Conn) bool {
		client := tls.Client(conn, hy3TLS())
		_ = client.SetDeadline(time.Now().Add(time.Second))
		return client.Handshake() == nil
	}
	// 认证过的客户端（从 127.0.0.1 连）不在认证前名册里。
	viaTCP := dialHY3(t, port, hy3client.Options{Caps: hy3wire.CapTCPFallback, TCPFallback: true})
	var held []net.Conn
	for range hy3TCPFallbackPerSource {
		held = append(held, dial("127.0.0.1"))
	}
	time.Sleep(200 * time.Millisecond) // 等接客循环登记完
	hy3EchoRoundTrip(t, viaTCP)
	// 同源再来一条：最老的空连接被关，新来的照常握手。
	if !handshakes(dial("127.0.0.1")) {
		t.Fatal("同源超出名额时新来的握不了手")
	}
	_ = held[0].SetReadDeadline(time.Now().Add(time.Second))
	if _, err := held[0].Read(make([]byte, 1)); err == nil || isTimeoutErr(err) {
		t.Fatalf("同源超出名额时最老的一条没被关：%v", err)
	}
	if !handshakes(dial("127.0.0.3")) {
		t.Fatal("别的来源握手失败")
	}
}

type fixedRemoteConn struct {
	net.Conn
	remote net.Addr
}

func (c fixedRemoteConn) RemoteAddr() net.Addr { return c.remote }

// 认证后的回落连接按用户计：一个用户至多 hy3TCPFallbackPerUser 条，多出的当场关掉；别的用户不受影响。
func TestHY3TCPFallbackPerUserCap(t *testing.T) {
	conns := newHY3TCPFallbackConns()
	open := func(i int) (net.Conn, net.Addr) {
		server, client := net.Pipe()
		t.Cleanup(func() { _ = server.Close(); _ = client.Close() })
		remote := &net.TCPAddr{IP: net.IPv4(192, 0, 2, byte(1+i/16)), Port: 40000 + i}
		t.Cleanup(conns.add(fixedRemoteConn{Conn: server, remote: remote}))
		return client, remote
	}
	closed := func(client net.Conn) bool {
		_ = client.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		_, err := client.Read(make([]byte, 1))
		return err != nil && !isTimeoutErr(err)
	}
	for i := range hy3TCPFallbackPerUser {
		client, remote := open(i)
		conns.authenticated(remote, 7)
		if closed(client) {
			t.Fatalf("第 %d 条在用户名额内被关", i+1)
		}
	}
	client, remote := open(hy3TCPFallbackPerUser)
	conns.authenticated(remote, 7)
	if !closed(client) {
		t.Fatal("用户名额满了，多出的连接没被关")
	}
	other, otherRemote := open(hy3TCPFallbackPerUser + 1)
	conns.authenticated(otherRemote, 8)
	if closed(other) {
		t.Fatal("别的用户被关")
	}
	conns.preauth.mu.Lock()
	defer conns.preauth.mu.Unlock()
	if conns.preauth.all.Len() != 1 { // 只剩被关掉、还没走到 done 的那一条
		t.Fatalf("认证过的连接还占着认证前名额：%d", conns.preauth.all.Len())
	}
}

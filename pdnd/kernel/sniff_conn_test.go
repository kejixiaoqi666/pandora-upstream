package kernel

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

// sniffTarget 是本机回环上的目标：accepted 数连进来的连接；banner 非空时先发它（服务端先说话），否则原样回显。
type sniffTarget struct {
	ln       net.Listener
	accepted atomic.Int32
}

func newSniffTarget(t *testing.T, banner string) *sniffTarget {
	t.Helper()
	allowLoopbackTargets(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &sniffTarget{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.accepted.Add(1)
			go func() {
				defer c.Close()
				if banner != "" {
					_, _ = c.Write([]byte(banner))
				}
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return s
}

func (s *sniffTarget) meta() (route.Meta, M.Socksaddr) {
	ap := s.ln.Addr().(*net.TCPAddr).AddrPort()
	return route.Meta{IP: ap.Addr(), Port: ap.Port(), Network: "tcp", SourceIP: netip.MustParseAddr("203.0.113.9")}, M.SocksaddrFromNetIP(ap)
}

func sniffPlane(t *testing.T, routes ...core.Route) *routedDataPlane {
	t.Helper()
	rt, err := Build(&core.Routing{Routes: routes})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return &routedDataPlane{current: rt}
}

func testClientHello(t *testing.T, serverName string) []byte {
	t.Helper()
	c, s := net.Pipe()
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 64<<10)
		n, _ := s.Read(buf)
		_ = s.Close()
		got <- buf[:n]
	}()
	_ = tls.Client(c, &tls.Config{ServerName: serverName, InsecureSkipVerify: true}).Handshake()
	_ = c.Close()
	return <-got
}

func TestSniffConnRoutesBySNI(t *testing.T) {
	target := newSniffTarget(t, "")
	p := sniffPlane(t, core.Route{Matcher: map[string]any{"domain_suffix": "blocked.test"}, OutboundTag: BlockTag})
	meta, dest := target.meta()

	// SNI 命中拦截规则：拨号被拒，目标一条连接都没收到
	conn, err := p.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := conn.(*sniffConn); !ok {
		t.Fatalf("只有 IP、规则用到域名，应先嗅探：%T", conn)
	}
	if _, err := conn.Write(testClientHello(t, "x.blocked.test")); err == nil {
		t.Fatal("SNI 命中 block 应写失败")
	}
	_ = conn.Close()

	// 别的 SNI：直连，攒的字节原样到达，回显能读回
	conn, err = p.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hello := testClientHello(t, "ok.test")
	if _, err := conn.Write(hello); err != nil {
		t.Fatal(err)
	}
	back := make([]byte, len(hello))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conn, back); err != nil || string(back) != string(hello) {
		t.Fatalf("回显不符：err=%v", err)
	}
	if n := target.accepted.Load(); n != 1 {
		t.Fatalf("目标应只收到 1 条连接，实际 %d", n)
	}
	if conn.(*sniffConn).DirectWrite() == nil {
		t.Fatal("拨号后应交出上游，供转发切回 splice")
	}
}

func TestSniffConnAppProtocolAndServerFirst(t *testing.T) {
	prev := SniffTimeout()
	SetSniffTimeout(50 * time.Millisecond)
	t.Cleanup(func() { SetSniffTimeout(prev) })

	target := newSniffTarget(t, "220 ready\r\n")
	p := sniffPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "http"}, OutboundTag: BlockTag})
	meta, dest := target.meta()

	conn, err := p.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: a.test\r\n\r\n")); err == nil {
		t.Fatal("HTTP 命中 app_protocol=http 的拦截规则应写失败")
	}
	_ = conn.Close()

	// 服务端先说话：客户端不发数据，超时后按 IP 拨号，读得到欢迎语
	conn, err = p.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	buf := make([]byte, 64)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := conn.Read(buf)
	if err != nil || string(buf[:n]) != "220 ready\r\n" {
		t.Fatalf("服务端先说话：%q err=%v", buf[:n], err)
	}
}

func TestSniffConnSkipAndClose(t *testing.T) {
	target := newSniffTarget(t, "")
	p := sniffPlane(t, core.Route{Matcher: map[string]any{"domain_suffix": "blocked.test"}, OutboundTag: BlockTag})
	meta, dest := target.meta()

	// 目标本来就带域名：不嗅探，直接拨号
	withDomain := meta
	withDomain.Domain = "ok.test"
	conn, err := p.DialTCP(context.Background(), withDomain, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := conn.(*sniffConn); ok {
		t.Fatal("带域名的目标不该嗅探")
	}
	_ = conn.Close()

	// 拨号前关闭：读立即返回错误，之后也不会再拨号
	conn, err = p.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	before := target.accepted.Load()
	_ = conn.Close()
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("关闭后读应出错")
	}
	time.Sleep(SniffTimeout() + 100*time.Millisecond)
	if target.accepted.Load() != before {
		t.Fatal("关闭后不该再拨号")
	}
}

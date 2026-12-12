package outbound

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"io"
	"math/big"
	"net"
	"testing"
	"time"

	anytls "github.com/anytls/sing-anytls"
	"github.com/anytls/sing-anytls/padding"
	hy2 "github.com/sagernet/sing-quic/hysteria2"
	"github.com/sagernet/sing-quic/tuic"
	vmess "github.com/sagernet/sing-vmess"
	"github.com/sagernet/sing-vmess/vless"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	aTLS "github.com/sagernet/sing/common/tls"
)

// 回环测试：用各协议库自带的服务端（trojan 用手写的最小服务端）起在本机，节点端出站拨过去，
// 验证 TCP 回显、目标地址原样送达、UDP 回显。证书是自签的，客户端用 insecure。

const (
	testProxyUUID     = "b831381d-6324-4d53-ad4f-8cda48b30811"
	testProxyPassword = "proxy-test-password"
	testProxyTarget   = "example.com:443"
)

type netDialer struct{}

func (netDialer) DialContext(ctx context.Context, network string, dest M.Socksaddr) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, dest.String())
}

func (netDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return net.ListenPacket("udp", "127.0.0.1:0")
}

type echoHandler struct{ dest chan M.Socksaddr }

func newEchoHandler() *echoHandler { return &echoHandler{dest: make(chan M.Socksaddr, 16)} }

func (h *echoHandler) NewConnectionEx(_ context.Context, conn net.Conn, _ M.Socksaddr, dest M.Socksaddr, onClose N.CloseHandlerFunc) {
	select {
	case h.dest <- dest:
	default:
	}
	go func() {
		_, _ = io.Copy(conn, conn)
		_ = conn.Close()
		if onClose != nil {
			onClose(nil)
		}
	}()
}

func (h *echoHandler) NewPacketConnectionEx(_ context.Context, conn N.PacketConn, _ M.Socksaddr, _ M.Socksaddr, onClose N.CloseHandlerFunc) {
	go func() {
		defer func() {
			_ = conn.Close()
			if onClose != nil {
				onClose(nil)
			}
		}()
		for {
			b := buf.NewPacket()
			dest, err := conn.ReadPacket(b)
			if err != nil {
				b.Release()
				return
			}
			// 回包要给协议头留前置空间，读进来的缓冲是从 0 开始的，换一块再写。
			reply := buf.NewPacket()
			reply.Resize(64, 0)
			_, _ = reply.Write(b.Bytes())
			b.Release()
			if err := conn.WritePacket(reply, dest); err != nil {
				return
			}
		}
	}()
}

func testServerCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "proxy.test"},
		DNSNames: []string{"proxy.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// serveTCP 起一个 TCP（可选 TLS）监听，每条连接交给 serve。
func serveTCP(t *testing.T, withTLS bool, serve func(net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if withTLS {
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{testServerCert(t)}, MinVersion: tls.VersionTLS12})
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func newTestOutbound(t *testing.T, typ string, settings map[string]any) Outbound {
	t.Helper()
	out, err := New(Options{Tag: "x", Type: typ, Settings: settings, Dialer: netDialer{}})
	if err != nil {
		t.Fatalf("构造 %s: %v", typ, err)
	}
	t.Cleanup(func() { _ = out.Close() })
	return out
}

func assertTCPEcho(t *testing.T, out Outbound, h *echoHandler) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := out.DialTCP(ctx, M.ParseSocksaddr(testProxyTarget))
	if err != nil {
		t.Fatalf("DialTCP: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	msg := []byte("hello through proxy")
	if _, err := conn.Write(msg); err != nil {
		t.Fatalf("写: %v", err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("读: %v", err)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("回显不一致: %q", got)
	}
	if h != nil {
		select {
		case d := <-h.dest:
			if d.String() != testProxyTarget {
				t.Fatalf("目标地址 = %s", d)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("服务端没收到目标地址")
		}
	}
}

func assertUDPEcho(t *testing.T, out Outbound) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dest := M.ParseSocksaddr("10.0.0.1:53")
	pc, err := out.ListenUDP(ctx, dest)
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer pc.Close()
	// QUIC 数据报不保证送达（会话刚建好时首包可能丢），有的实现也不认读截止时间：
	// 另起 goroutine 读，没回就每 300 毫秒重发，总时限到了关掉连接判失败。
	type result struct {
		data string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		b := make([]byte, 64)
		n, _, err := pc.ReadFrom(b)
		got <- result{string(b[:n]), err}
	}()
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := pc.WriteTo([]byte("ping"), dest.UDPAddr()); err != nil {
			t.Fatalf("WriteTo: %v", err)
		}
		select {
		case r := <-got:
			if r.err != nil {
				t.Fatalf("ReadFrom: %v", r.err)
			}
			if r.data != "ping" {
				t.Fatalf("UDP 回显 = %q", r.data)
			}
			return
		case <-tick.C:
		case <-deadline:
			_ = pc.Close()
			t.Fatal("UDP 10 秒内没有回显")
		}
	}
}

func tlsSettings(port int, extra map[string]any) map[string]any {
	m := map[string]any{"server": "127.0.0.1", "server_port": port, "tls": true, "sni": "proxy.test", "insecure": true}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func startVLESS(t *testing.T, flow string) (int, *echoHandler) {
	h := newEchoHandler()
	svc := vless.NewService[string](logger.NOP(), h)
	svc.UpdateUsers([]string{"u"}, []string{testProxyUUID}, []string{flow})
	port := serveTCP(t, true, func(c net.Conn) {
		_ = svc.NewConnection(context.Background(), c, M.SocksaddrFromNet(c.RemoteAddr()), nil)
	})
	return port, h
}

func TestVLESSOverTLS(t *testing.T) {
	port, h := startVLESS(t, "")
	out := newTestOutbound(t, "vless", tlsSettings(port, map[string]any{"uuid": testProxyUUID}))
	assertTCPEcho(t, out, h)
	assertUDPEcho(t, out)
}

func TestVLESSVisionOverTLS(t *testing.T) {
	if raceEnabled {
		t.Skip("上游 vision 服务端在 checkptr 下会被判死，见 race_on_test.go")
	}
	port, h := startVLESS(t, flowVision)
	out := newTestOutbound(t, "vless", tlsSettings(port, map[string]any{"uuid": testProxyUUID, "flow": flowVision}))
	assertTCPEcho(t, out, h)
}

func TestVMessPlain(t *testing.T) {
	h := newEchoHandler()
	svc := vmess.NewService[string](h)
	if err := svc.UpdateUsers([]string{"u"}, []string{testProxyUUID}, []int{0}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(); err != nil {
		t.Fatal(err)
	}
	port := serveTCP(t, false, func(c net.Conn) {
		_ = svc.NewConnection(context.Background(), c, M.SocksaddrFromNet(c.RemoteAddr()), nil)
	})
	out := newTestOutbound(t, "vmess", map[string]any{"server": "127.0.0.1", "server_port": port, "uuid": testProxyUUID, "security": "aes-128-gcm"})
	assertTCPEcho(t, out, h)
	assertUDPEcho(t, out)
}

// serveTrojan 是最小的 Trojan 服务端：核对密码，TCP 回显，UDP 按分帧原样回。
func serveTrojan(t *testing.T, dest chan<- M.Socksaddr) func(net.Conn) {
	sum := sha256.Sum224([]byte(testProxyPassword))
	want := hex.EncodeToString(sum[:])
	return func(c net.Conn) {
		defer c.Close()
		r := bufio.NewReader(c)
		key := make([]byte, 58)
		if _, err := io.ReadFull(r, key); err != nil || string(key[:56]) != want {
			return
		}
		cmd, err := r.ReadByte()
		if err != nil {
			return
		}
		addr, err := M.SocksaddrSerializer.ReadAddrPort(r)
		if err != nil {
			return
		}
		if _, err := r.Discard(2); err != nil {
			return
		}
		dest <- addr
		if cmd == trojanCmdTCP {
			_, _ = io.Copy(c, r)
			return
		}
		for {
			pAddr, err := M.SocksaddrSerializer.ReadAddrPort(r)
			if err != nil {
				return
			}
			var hdr [4]byte
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				return
			}
			payload := make([]byte, binary.BigEndian.Uint16(hdr[:2]))
			if _, err := io.ReadFull(r, payload); err != nil {
				return
			}
			var out bytes.Buffer
			_ = M.SocksaddrSerializer.WriteAddrPort(&out, pAddr)
			out.Write(hdr[:])
			out.Write(payload)
			if _, err := c.Write(out.Bytes()); err != nil {
				return
			}
		}
	}
}

func TestTrojanOverTLS(t *testing.T) {
	h := newEchoHandler()
	port := serveTCP(t, true, serveTrojan(t, h.dest))
	// trojan 自带 TLS：不写 tls 也要走 TLS
	settings := tlsSettings(port, map[string]any{"password": testProxyPassword})
	delete(settings, "tls")
	out := newTestOutbound(t, "trojan", settings)
	assertTCPEcho(t, out, h)
	assertUDPEcho(t, out)
}

func TestAnyTLS(t *testing.T) {
	h := newEchoHandler()
	svc, err := anytls.NewService(anytls.ServiceConfig{PaddingScheme: padding.DefaultPaddingScheme, Users: []anytls.User{{Name: "u", Password: testProxyPassword}},
		Handler: h, Logger: logger.NOP()})
	if err != nil {
		t.Fatal(err)
	}
	port := serveTCP(t, true, func(c net.Conn) {
		_ = svc.NewConnection(context.Background(), c, M.SocksaddrFromNet(c.RemoteAddr()), nil)
	})
	out := newTestOutbound(t, "anytls", tlsSettings(port, map[string]any{"password": testProxyPassword}))
	assertTCPEcho(t, out, h)
	if _, err := out.ListenUDP(context.Background(), M.ParseSocksaddr("10.0.0.1:53")); err != ErrUDPNotSupported {
		t.Fatalf("anytls UDP 应报不支持, got %v", err)
	}
}

type testQUICServerTLS struct{ std *tls.Config }

func (c *testQUICServerTLS) ServerName() string                  { return c.std.ServerName }
func (c *testQUICServerTLS) SetServerName(v string)              { c.std.ServerName = v }
func (c *testQUICServerTLS) NextProtos() []string                { return c.std.NextProtos }
func (c *testQUICServerTLS) SetNextProtos(v []string)            { c.std.NextProtos = v }
func (c *testQUICServerTLS) STDConfig() (*aTLS.STDConfig, error) { return c.std, nil }
func (c *testQUICServerTLS) Client(net.Conn) (aTLS.Conn, error)  { return nil, net.ErrClosed }
func (c *testQUICServerTLS) Clone() aTLS.Config                  { return &testQUICServerTLS{std: c.std.Clone()} }
func (c *testQUICServerTLS) Start() error                        { return nil }
func (c *testQUICServerTLS) Close() error                        { return nil }
func (c *testQUICServerTLS) Server(net.Conn) (aTLS.Conn, error)  { return nil, net.ErrClosed }

func quicServerTLS(t *testing.T) *testQUICServerTLS {
	return &testQUICServerTLS{std: &tls.Config{Certificates: []tls.Certificate{testServerCert(t)},
		NextProtos: []string{"h3"}, MinVersion: tls.VersionTLS13}}
}

func listenUDP(t *testing.T) net.PacketConn {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc
}

func TestHysteria2(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h := newEchoHandler()
	svc, err := hy2.NewService[string](hy2.ServiceOptions{Context: ctx, Logger: logger.NOP(),
		TLSConfig: quicServerTLS(t), Handler: h, SalamanderPassword: "obfs-pw"})
	if err != nil {
		t.Fatal(err)
	}
	svc.UpdateUsers([]string{"u"}, []string{testProxyPassword})
	pc := listenUDP(t)
	if err := svc.Start(pc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	port := pc.LocalAddr().(*net.UDPAddr).Port
	out := newTestOutbound(t, "hysteria2", map[string]any{"server": "127.0.0.1", "server_port": port,
		"password": testProxyPassword, "obfs_password": "obfs-pw", "sni": "proxy.test", "insecure": true})
	assertTCPEcho(t, out, h)
	assertUDPEcho(t, out)
}

func TestTUIC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h := newEchoHandler()
	svc, err := tuic.NewService[string](tuic.ServiceOptions{Context: ctx, Logger: logger.NOP(),
		TLSConfig: quicServerTLS(t), AuthTimeout: 3 * time.Second, Handler: h})
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ := parseUUID(map[string]any{"uuid": testProxyUUID})
	svc.UpdateUsers([]string{"u"}, [][16]byte{id}, []string{testProxyPassword})
	pc := listenUDP(t)
	if err := svc.Start(pc); err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	out := newTestOutbound(t, "tuic", map[string]any{"server": "127.0.0.1", "server_port": port,
		"uuid": testProxyUUID, "password": testProxyPassword, "sni": "proxy.test", "insecure": true,
		"congestion_control": "bbr"})
	assertTCPEcho(t, out, h)
	assertUDPEcho(t, out)
}

func TestProxyClientsRejectBadSettings(t *testing.T) {
	cases := []struct {
		typ      string
		settings map[string]any
	}{
		{"vless", map[string]any{"server": "a.example", "server_port": 443, "uuid": "not-a-uuid"}},
		{"vless", map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID, "flow": flowVision}},
		{"vless", map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID, "flow": "xtls-rprx-direct"}},
		{"vless", map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID, "network": "ws"}},
		{"vless", map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID, "reality_public_key": "short"}},
		{"vless", map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID,
			"reality_public_key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}},
		{"vmess", map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID, "security": "aes-128-cfb"}},
		{"vmess", map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID, "alter_id": 64}},
		{"trojan", map[string]any{"server": "a.example", "server_port": 443}},
		{"anytls", map[string]any{"server": "a.example", "server_port": 443}},
		{"hysteria2", map[string]any{"server": "a.example", "server_port": 443}},
		{"hysteria2", map[string]any{"server": "a.example", "server_port": 443, "password": "x", "fingerprint": "chrome"}},
		{"tuic", map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID, "udp_relay_mode": "x"}},
	}
	for _, c := range cases {
		if _, err := New(Options{Tag: "x", Type: c.typ, Settings: c.settings, Dialer: netDialer{}}); err == nil {
			t.Errorf("%s %v 应当被拒绝", c.typ, c.settings)
		}
	}
	// REALITY 参数齐全时可以构造（握手在拨号时才做）
	ok := map[string]any{"server": "a.example", "server_port": 443, "uuid": testProxyUUID, "flow": flowVision,
		"reality_public_key": "jNXHt1yRo0vDuchQlIP6Z0ZvjT3KtzVI-T4E7RoLJS0", "reality_short_id": "0123abcd", "sni": "www.example.com", "fingerprint": "chrome"}
	if _, err := New(Options{Tag: "x", Type: "vless", Settings: ok, Dialer: netDialer{}}); err != nil {
		t.Fatalf("REALITY vless 构造失败: %v", err)
	}
}

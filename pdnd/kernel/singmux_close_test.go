package kernel

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	mux "github.com/sagernet/sing-mux"
	"github.com/sagernet/sing-shadowsocks/shadowaead"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"github.com/aegispanel/nodeagent/core"
	nativeShadowTLS "github.com/aegispanel/nodeagent/internal/nativewire/shadowtls"
	"github.com/aegispanel/nodeagent/route"
)

// singMuxSlowUpstream 是 TCP 子流的上游：头一次 Write 先关 writing 报到，再睡 delay 才返回写满，
// 让子流的最后一次 Add 落在适配器 Close 开始之后。
type singMuxSlowUpstream struct {
	delay                 time.Duration
	writing, closed       chan struct{}
	writingOnce, closeOne sync.Once
}

func (u *singMuxSlowUpstream) Write(p []byte) (int, error) {
	u.writingOnce.Do(func() { close(u.writing) })
	time.Sleep(u.delay)
	return len(p), nil
}

func (u *singMuxSlowUpstream) Read([]byte) (int, error) {
	<-u.closed
	return 0, io.EOF
}

func (u *singMuxSlowUpstream) Close() error {
	u.closeOne.Do(func() { close(u.closed) })
	return nil
}

func (u *singMuxSlowUpstream) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (u *singMuxSlowUpstream) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (u *singMuxSlowUpstream) SetDeadline(time.Time) error      { return nil }
func (u *singMuxSlowUpstream) SetReadDeadline(time.Time) error  { return nil }
func (u *singMuxSlowUpstream) SetWriteDeadline(time.Time) error { return nil }

// singMuxSlowPlane 把子流拨到慢上游；ShadowTLS 的握手照常拨到 decoy。
type singMuxSlowPlane struct {
	up    *singMuxSlowUpstream
	decoy string
}

func (p singMuxSlowPlane) DialTCP(ctx context.Context, meta route.Meta, _ M.Socksaddr) (net.Conn, error) {
	if meta.Protocol == "shadowtls-handshake" {
		return N.SystemDialer.DialContext(ctx, "tcp", M.ParseSocksaddr(p.decoy))
	}
	return p.up, nil
}

func (singMuxSlowPlane) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	return nil, fmt.Errorf("用例只开 TCP")
}

// startShadowTLSDecoy 起 ShadowTLS 握手用的 TLS 服务端，每条连接握手完就挂着。
func startShadowTLSDecoy(t *testing.T) string {
	t.Helper()
	certPath, keyPath := testXHTTPServerCertFiles(t)
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	decoy, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = decoy.Close() })
	go func() {
		for {
			conn, err := decoy.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if tlsConn, ok := conn.(*tls.Conn); ok {
					_ = tlsConn.Handshake()
				}
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return decoy.Addr().String()
}

// 真适配器、真 sing-mux 客户端（smux）：上游写入要睡 400ms，子流的最后一次 Add 落在 Close
// 开始之后。Close 返回后的快照里要有这笔：五个带 sing-mux 的入站各自把子流接进了自己会等的
// wg（ShadowTLS 接的是内层 SS，它的 Close 要关内层）。接错 wg 或 Close 不等，都是上行 0。
// 只接错 closed 或 mu（wg 对）抓不到：这里的子流都在 Close 之前起来，只影响 Close 之后才来的子流能不能被拒。
func TestSingMuxCloseWaitsInFlightSubStream(t *testing.T) {
	cases := singMuxTestProtos()
	decoy := startShadowTLSDecoy(t)
	cases = append(cases, singMuxTestProto{name: "shadowtls", proto: "shadowtls", uuid: "sing-mux-shadowtls-inner",
		raw: map[string]any{"password": "sing-mux-shadowtls-outer", "server": decoy, "strict": false},
		dial: func(port int, user core.User, destination M.Socksaddr) (net.Conn, error) {
			client, err := nativeShadowTLS.NewClient(nativeShadowTLS.ClientConfig{Version: 3, Password: "sing-mux-shadowtls-outer", Server: M.ParseSocksaddr(fmt.Sprintf("127.0.0.1:%d", port)), Dialer: N.SystemDialer, TLSHandshake: nativeShadowTLS.DefaultTLSHandshakeFunc("sing-mux-shadowtls-outer", &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"}), Logger: logger.NOP()}) //nolint:gosec -- 回环上的临时证书。
			if err != nil {
				return nil, err
			}
			outer, err := client.DialContext(context.Background())
			if err != nil {
				return nil, err
			}
			method, err := shadowaead.New("aes-256-gcm", nil, user.UUID)
			if err != nil {
				_ = outer.Close()
				return nil, err
			}
			return method.DialEarlyConn(outer, destination), nil
		}})
	for _, p := range cases {
		t.Run(p.name, func(t *testing.T) {
			user := core.User{ID: 7310, UUID: p.uuid}
			up := &singMuxSlowUpstream{delay: 400 * time.Millisecond, writing: make(chan struct{}), closed: make(chan struct{})}
			port := reserveTCPAndUDPPort(t)
			spec := InboundSpec{Config: core.InboundConfig{Tag: "singmux-close-" + p.name, Protocol: p.proto, Listen: "127.0.0.1", Port: port, Raw: p.raw}}
			a, err := NewDefaultAdapterRegistry().New(spec)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Validate(spec); err != nil {
				t.Fatal(err)
			}
			if err := a.AddUsers([]core.User{user}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := a.Start(ctx, spec, AdapterHooks{DataPlane: singMuxSlowPlane{up: up, decoy: decoy}}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Close() })
			dialer := &singMuxTestDialer{dial: func(destination M.Socksaddr) (net.Conn, error) { return p.dial(port, user, destination) }}
			client, err := mux.NewClient(mux.Options{Dialer: dialer, Protocol: "smux", MaxConnections: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			conn, err := client.DialContext(ctx, "tcp", M.ParseSocksaddr("192.0.2.1:80"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			payload := "in-flight-when-close-starts"
			if _, err := conn.Write([]byte(payload)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-up.writing:
			case <-time.After(3 * time.Second):
				t.Fatal("子流 3 秒内没写到上游")
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
			traffic, err := a.SnapshotTraffic()
			if err != nil {
				t.Fatal(err)
			}
			var got int64
			for _, tr := range traffic {
				if tr.ID == user.ID {
					got += tr.Upload
				}
			}
			if got != int64(len(payload)) {
				t.Fatalf("Close 之后的快照上行 %d，期望 %d（Close 没等在途的子流）", got, len(payload))
			}
		})
	}
}

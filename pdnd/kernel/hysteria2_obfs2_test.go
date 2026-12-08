package kernel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/hy3wire"
	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
	"github.com/aegispanel/nodeagent/outbound"
	hy2 "github.com/sagernet/sing-quic/hysteria2"
	M "github.com/sagernet/sing/common/metadata"
)

// 测试用的虚构凭据。
const (
	hy3TestUser = "hy3-user"
	hy3TestObfs = "hy3-obfs-test"
)

// startHY3Node 起一个 hysteria2 入站（回声数据面），返回端口。extra 合进配置。
func startHY3Node(t *testing.T, extra map[string]any) int {
	t.Helper()
	port := reservePort(t)
	startHY3NodeOn(t, port, extra)
	return port
}

// startHY3NodeOn 同上，端口由调用方给。
func startHY3NodeOn(t *testing.T, port int, extra map[string]any) {
	t.Helper()
	certPath, keyPath := testXHTTPServerCertFiles(t)
	raw := map[string]any{"cert_path": certPath, "key_path": keyPath, "network": "udp"}
	for k, v := range extra {
		raw[k] = v
	}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: "127.0.0.1", Port: port, Raw: raw}}
	adapter, err := newHysteria2Adapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	if err := adapter.AddUsers([]core.User{{ID: 7, UUID: hy3TestUser}}); err != nil {
		t.Fatal(err)
	}
}

func hy3TLS() *tls.Config {
	return &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, ServerName: "localhost"}
}

func dialHY3(t *testing.T, port int, opts hy3client.Options) *hy3client.Client {
	t.Helper()
	opts.Server = "127.0.0.1:" + strconv.Itoa(port)
	if opts.Password == "" {
		opts.Password = hy3TestUser
	}
	if opts.TLS == nil {
		opts.TLS = hy3TLS()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := hy3client.Dial(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// 经 HY3 客户端走大块 TCP 与各种长度的 UDP，字节逐一对上。
func hy3EchoRoundTrip(t *testing.T, c *hy3client.Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tcp, err := c.DialTCP(ctx, "echo.test:80")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	payload := make([]byte, 2<<20)
	_, _ = rand.Read(payload)
	go func() { _, _ = tcp.Write(payload) }()
	_ = tcp.SetReadDeadline(time.Now().Add(20 * time.Second))
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(tcp, got); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("TCP 大块回显不一致 err=%v", err)
	}
	udp, err := c.ListenUDP()
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	for i, size := range []int{1, 64, 1200, 1350, 3000, 512} {
		data := bytes.Repeat([]byte{byte(i + 1)}, size)
		if err := udp.WriteTo(data, "127.0.0.1:53"); err != nil {
			t.Fatal(err)
		}
		readCtx, readCancel := context.WithTimeout(ctx, 3*time.Second)
		p, err := udp.ReadFrom(readCtx)
		readCancel()
		if err != nil || !bytes.Equal(p.Data, data) {
			t.Fatalf("第 %d 个 UDP 包（%d 字节）回显 err=%v", i, size, err)
		}
	}
}

func TestHY3Obfs2RoundTrip(t *testing.T) {
	port := startHY3Node(t, map[string]any{"obfs": map[string]any{"type": "obfs2", "password": hy3TestObfs}})
	c := dialHY3(t, port, hy3client.Options{Obfs2Password: hy3TestObfs, Caps: hy3wire.CapObfs2})
	if !c.Caps.Has(hy3wire.CapObfs2) {
		t.Fatalf("服务端应回 obfs2 能力，实际 %q", c.Caps)
	}
	hy3EchoRoundTrip(t, c)
}

// 不认 obfs2 的客户端（Salamander、明文 HY2、口令错的 obfs2）一律连不上。
func TestHY3Obfs2RejectsOtherClients(t *testing.T) {
	port := startHY3Node(t, map[string]any{"obfs": map[string]any{"type": "obfs2", "password": hy3TestObfs}})
	for name, salamander := range map[string]string{"plain": "", "salamander": hy3TestObfs} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		client, err := hy2.NewClient(hy2.ClientOptions{
			Context: ctx, Dialer: outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil),
			ServerAddress: M.ParseSocksaddr("127.0.0.1:" + strconv.Itoa(port)), Password: hy3TestUser,
			SalamanderPassword: salamander,
			TLSConfig:          &hysteria2TLSConfig{std: hy3TLS()},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80")); err == nil {
			t.Fatalf("%s 客户端不该连上 obfs2 节点", name)
		}
		_ = client.CloseWithError(nil)
		cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := hy3client.Dial(ctx, hy3client.Options{Server: "127.0.0.1:" + strconv.Itoa(port), Password: hy3TestUser, Obfs2Password: "wrong", TLS: hy3TLS()}); err == nil {
		t.Fatal("obfs2 口令错不该连上")
	}
}

// 抗探测：随机包、重放截获的握手包，服务端一个字节都不回。
func TestHY3Obfs2SilentToProbesAndReplay(t *testing.T) {
	port := startHY3Node(t, map[string]any{"obfs": map[string]any{"type": "obfs2", "password": hy3TestObfs}})
	server := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}

	// 经一个记录首包的中继连一次，拿到真客户端的 Initial（密文）。
	relay, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	upstream, err := net.DialUDP("udp4", nil, server)
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	firstPacket := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 2048)
		var client net.Addr
		for {
			n, addr, err := relay.ReadFrom(buf)
			if err != nil {
				return
			}
			client = addr
			select {
			case firstPacket <- append([]byte(nil), buf[:n]...):
			default:
			}
			_, _ = upstream.Write(buf[:n])
			go func(dst net.Addr) {
				back := make([]byte, 2048)
				for {
					_ = upstream.SetReadDeadline(time.Now().Add(5 * time.Second))
					m, err := upstream.Read(back)
					if err != nil {
						return
					}
					_, _ = relay.WriteTo(back[:m], dst)
				}
			}(client)
		}
	}()
	c := dialHY3(t, relay.LocalAddr().(*net.UDPAddr).Port, hy3client.Options{Obfs2Password: hy3TestObfs})
	_ = c.Close()
	initial := <-firstPacket

	probe, err := net.DialUDP("udp4", nil, server)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	junk := make([]byte, 1250)
	_, _ = rand.Read(junk)
	for _, pkt := range [][]byte{junk, initial, initial} {
		if _, err := probe.Write(pkt); err != nil {
			t.Fatal(err)
		}
	}
	_ = probe.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	if n, err := probe.Read(make([]byte, 2048)); err == nil {
		t.Fatalf("服务端对探测或重放回了 %d 字节", n)
	}
}

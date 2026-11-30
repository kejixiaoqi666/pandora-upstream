package kernel

import (
	"context"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

// hy3NetRecorder 记下 HY3 出站经拨号器开过哪些承载；blackhole 非空时 UDP 改连一个只收不回的地址，模拟运营商封 UDP。
type hy3NetRecorder struct {
	inner     outbound.Dialer
	blackhole string
	mu        sync.Mutex
	nets      []string
}

func (d *hy3NetRecorder) DialContext(ctx context.Context, network string, dest M.Socksaddr) (net.Conn, error) {
	d.mu.Lock()
	d.nets = append(d.nets, network)
	d.mu.Unlock()
	if network == "udp" && d.blackhole != "" {
		return (&net.Dialer{}).DialContext(ctx, "udp", d.blackhole)
	}
	return d.inner.DialContext(ctx, network, dest)
}

func (d *hy3NetRecorder) ListenPacket(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	return d.inner.ListenPacket(ctx, dest)
}

func (d *hy3NetRecorder) used() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.nets)
}

// hy3AutoRoundTrip 用订阅里的写法（caps 带 tcp-fallback、不写 tcp_fallback）建 HY3 出站，经它走一次 TCP 回声。
func hy3AutoRoundTrip(t *testing.T, port int, d *hy3NetRecorder) {
	t.Helper()
	out, err := outbound.New(outbound.Options{Tag: "hy3-auto", Type: "hy3", Dialer: d, Settings: map[string]any{
		"server": "127.0.0.1", "server_port": port, "password": hy3TestUser, "insecure": true, "caps": "tcp-fallback",
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := out.DialTCP(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, "auto fallback"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("auto fallback"))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "auto fallback" {
		t.Fatalf("echo=%q err=%v", buf, err)
	}
}

// 节点支持 tcp-fallback 而客户端没有显式要求时，UDP 通就只走 UDP（TCP 承载逐包套 TLS，吞吐约减半、服务端 CPU 约三倍）。
func TestHY3AutoFallbackPrefersUDP(t *testing.T) {
	port := freeTCPUDPPort(t)
	startHY3NodeOn(t, port, map[string]any{"hy3_caps": "tcp-fallback"})
	d := &hy3NetRecorder{inner: outbound.NewDirect("network", "", nil)}
	hy3AutoRoundTrip(t, port, d)
	if got := d.used(); !slices.Contains(got, "udp") || slices.Contains(got, "tcp") {
		t.Fatalf("承载=%v，应只走 UDP", got)
	}
}

// UDP 被封（发出去没有任何回包）时，先试 UDP、超时后自动改走同端口的 TCP 回落，照常可用。
func TestHY3AutoFallbackUsesTCPWhenUDPBlocked(t *testing.T) {
	port := freeTCPUDPPort(t)
	startHY3NodeOn(t, port, map[string]any{"hy3_caps": "tcp-fallback"})
	hole, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hole.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := hole.ReadFrom(buf); err != nil {
				return
			}
		}
	}()
	d := &hy3NetRecorder{inner: outbound.NewDirect("network", "", nil), blackhole: hole.LocalAddr().String()}
	hy3AutoRoundTrip(t, port, d)
	if got := d.used(); !slices.Equal(got, []string{"udp", "tcp"}) {
		t.Fatalf("承载=%v，应先 UDP 后 TCP", got)
	}
}

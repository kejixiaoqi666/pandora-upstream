package kernel

import (
	"context"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

type halfClosePlane struct{ listener net.Listener }

func (p halfClosePlane) DialTCP(ctx context.Context, _ route.Meta, _ M.Socksaddr) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", p.listener.Addr().String())
}
func (p halfClosePlane) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	return nil, net.ErrClosed
}

// HY3 出站只发 FIN 后仍能收到目标在 FIN 之后才写的响应：出站 CloseWrite → NativeCore → 目标。
func TestHY3OutboundHalfClose(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		c, err := echo.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		b, err := io.ReadAll(c)
		if err != nil {
			return
		}
		_, _ = c.Write(append([]byte("after FIN:"), b...))
		_ = c.(*net.TCPConn).CloseWrite()
	}()
	cert, key := testXHTTPServerCertFiles(t)
	port := reservePort(t)
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"cert_path": cert, "key_path": key, "network": "udp"}}}
	a, err := newHysteria2Adapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.Start(ctx, spec, AdapterHooks{DataPlane: halfClosePlane{echo}}); err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.AddUsers([]core.User{{ID: 7, UUID: hy3TestUser}}); err != nil {
		t.Fatal(err)
	}
	out, err := outbound.New(outbound.Options{Tag: "halfclose", Type: "hy3", Dialer: outbound.NewDirect("network", "", nil), Settings: map[string]any{"server": "127.0.0.1", "server_port": port, "password": hy3TestUser, "insecure": true}})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	c, err := out.DialTCP(ctx, M.ParseSocksaddr("example.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "request "+strconv.Itoa(port))
	if err := c.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "after FIN:request "+strconv.Itoa(port) {
		t.Fatalf("lost response %q: %v", got, err)
	}
	<-serverDone
}

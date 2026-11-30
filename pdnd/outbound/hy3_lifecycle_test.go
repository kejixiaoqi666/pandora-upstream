package outbound

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

type blockedHY3Dialer struct {
	calls   atomic.Int32
	entered chan struct{}
}

func (d *blockedHY3Dialer) DialContext(ctx context.Context, _ string, _ M.Socksaddr) (net.Conn, error) {
	if d.calls.Add(1) == 1 {
		close(d.entered)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (d *blockedHY3Dialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("unexpected")
}

func TestHY3SharedHandshakeCancelAndClose(t *testing.T) {
	d := &blockedHY3Dialer{entered: make(chan struct{})}
	out, err := New(Options{Type: "hy3", Settings: map[string]any{"server": "node.test", "server_port": 443, "password": "public-fixture"}, Dialer: d})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := out.DialTCP(ctx, M.ParseSocksaddr("example.test:80")); first <- err }()
	<-d.entered
	cancel()
	select {
	case err := <-first:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("等待者无法独立取消")
	}
	closed := make(chan struct{})
	go func() { _ = out.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("关闭未中止共享握手")
	}
	if d.calls.Load() != 1 {
		t.Fatal("出现重复拨号")
	}
	if _, err := out.DialTCP(context.Background(), M.ParseSocksaddr("example.test:80")); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
}

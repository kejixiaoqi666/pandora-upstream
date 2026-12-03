package outbound

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/frawwire"
)

type frawFixtureDialer struct{ network transport.Net }

func (d frawFixtureDialer) FrawNetwork() (transport.Net, error) { return d.network, nil }
func (d frawFixtureDialer) DialContext(ctx context.Context, network string, dest M.Socksaddr) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, dest.String())
}
func (d frawFixtureDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("夹具只允许显式 WebRTC 网络")
}

// session 取一条能用的会话，没有就新建：测试里的写法，生产路径都走 sessionExcept。
func (f *frawOut) session(ctx context.Context) (*frawwire.Peer, error) {
	return f.sessionExcept(ctx, nil)
}

// firstPeer 返回最早建立且还活着的会话（没有则 nil）。
func (f *frawOut) firstPeer() *frawwire.Peer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruneLocked()
	if len(f.peers) == 0 {
		return nil
	}
	return f.peers[0]
}

func frawFixtureOutbound(t *testing.T, endpoint, pin string) *frawOut {
	t.Helper()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	settings := frawFixtureSettings()
	settings["endpoint"] = endpoint
	settings["certificate_sha256"] = pin
	settings["candidate_ips"] = []string{"127.0.0.1"}
	value, err := newFraw(Options{Settings: settings, Dialer: frawFixtureDialer{network}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = value.Close() })
	return value.(*frawOut)
}

func TestFrawRejectsUntrustedSignalBeforeCredentials(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	wrong := sha256.Sum256([]byte("wrong-public-certificate-fixture"))
	for _, pin := range []string{"", hex.EncodeToString(wrong[:])} {
		value := frawFixtureOutbound(t, server.URL, pin)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		_, err := value.session(ctx)
		cancel()
		if !errors.Is(err, errFrawConnect) {
			t.Fatalf("证书拒绝=%v", err)
		}
		if requests.Load() != 0 {
			t.Fatal("未可信证书下发送了认证请求")
		}
		if err := value.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFrawSharedHandshakeCancelAndClose(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	pin := sha256.Sum256(server.Certificate().Raw)
	value := frawFixtureOutbound(t, server.URL, hex.EncodeToString(pin[:]))
	ctx, cancel := context.WithCancel(t.Context())
	first := make(chan error, 1)
	go func() { _, err := value.session(ctx); first <- err }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("信令请求未到达")
	}
	cancel()
	select {
	case err := <-first:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("等待者取消=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("等待者未及时取消")
	}
	value.mu.Lock()
	inflight := value.connecting
	value.mu.Unlock()
	if inflight == nil {
		t.Fatal("一个等待者取消了共享握手")
	}
	second := make(chan error, 1)
	go func() { _, err := value.session(t.Context()); second <- err }()
	closed := make(chan struct{})
	go func() { _ = value.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close 未中断信令握手")
	}
	select {
	case err := <-second:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("关闭后等待者=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("关闭后等待者未退出")
	}
	if requests.Load() != 1 {
		t.Fatalf("共享握手请求数=%d", requests.Load())
	}
}

package outbound

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/frawwire"
	"github.com/aegispanel/nodeagent/internal/streamframe"
	"github.com/pion/transport/v5/stdnet"
	M "github.com/sagernet/sing/common/metadata"
)

// firstPeer 返回最早建立且还活着的会话（没有则 nil），只给测试看会话状态。
func (f *frawOut) firstPeer() *frawwire.Peer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruneLocked()
	if len(f.peers) == 0 {
		return nil
	}
	return f.peers[0]
}

// 客户端 Peer 空闲到点被回收后，下一个请求自动重新信令建链，调用方无感。
func TestFrawIdlePeerReclaimedAndRebuilt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	loopback := func(ip net.IP) bool { return ip.IsLoopback() }
	var signals atomic.Int32
	var password atomic.Value
	password.Store("")
	echo := func(_ context.Context, c net.Conn) {
		if _, _, err := frawwire.ReadRequest(c); err != nil {
			return
		}
		stream, err := streamframe.Accept(c, true)
		if err != nil {
			return
		}
		_, _ = io.Copy(stream, stream)
	}
	handler := frawwire.NewSignalHandler(func(user string) (string, bool) { return password.Load().(string), user == "public-user-fixture" },
		func(_ context.Context, _ string, offer string) (string, error) {
			signals.Add(1)
			peer, err := frawwire.NewPeer(ctx, frawwire.PeerOptions{Network: network, AllowIP: loopback, AllowRemoteIP: loopback, Handle: echo})
			if err != nil {
				return "", err
			}
			t.Cleanup(func() { _ = peer.Close() })
			return peer.Answer(ctx, offer)
		})
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	pin := sha256.Sum256(server.Certificate().Raw)
	value := frawFixtureOutbound(t, server.URL, hex.EncodeToString(pin[:]))
	value.idle = 300 * time.Millisecond
	password.Store(value.cfg.Password)
	dial := func() {
		c, err := value.DialTCP(ctx, M.ParseSocksaddr("127.0.0.1:9"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := c.Write([]byte("idle-rebuild")); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len("idle-rebuild"))
		if _, err := io.ReadFull(c, got); err != nil || string(got) != "idle-rebuild" {
			t.Fatalf("回声=%q err=%v", got, err)
		}
	}
	dial()
	first := value.firstPeer()
	select {
	case <-first.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("空闲 Peer 没被回收")
	}
	dial()
	if n := signals.Load(); n != 2 {
		t.Fatalf("回收后应重新信令一次，共 %d 次", n)
	}
}

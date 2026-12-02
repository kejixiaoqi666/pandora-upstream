package kernel

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/frawwire"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
)

func connectFrawPreshared(t *testing.T, ctx context.Context, a *frawAdapter, network transport.Net, user, password string) *frawwire.Peer {
	t.Helper()
	session := strings.Repeat("01", 16)
	serverWire, err := a.PreparePreshared(ctx, user, session, "controlled", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	client, err := frawwire.PreparePreshared(ctx, frawwire.PresharedOptions{
		PeerOptions: frawwire.PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow},
		Scope:       frawPresharedScope(a.spec.Config.Tag), User: user, Session: session,
		Role: "controlling", Password: password, Lifetime: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	done := make(chan error, 1)
	go func() {
		_, err := a.StartPreshared(ctx, user, session, client.Description(), &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 443})
		done <- err
	}()
	if err := client.Start(ctx, serverWire); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := a.StartPreshared(ctx, user, session, client.Description(), &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 443}); err == nil {
		t.Fatal("同一预共享会话被消费两次")
	}
	return client.Peer()
}

func TestFrawPresharedScopeAndClosed(t *testing.T) {
	left, network := newFrawPresharedAdapter(t, "left-public-fraw-tag")
	user := core.User{ID: 7, UUID: "public-preshared-user"}
	if err := left.AddUsers([]core.User{user}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	session := strings.Repeat("02", 16)
	if _, err := left.PreparePreshared(ctx, "7", session, "controlled", time.Minute); err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	// 只有scope不同；用户、session、角色配对均合法。
	remote, err := frawwire.PreparePreshared(ctx, frawwire.PresharedOptions{
		PeerOptions: frawwire.PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow},
		Scope:       frawPresharedScope("other-public-fraw-tag"), User: "7", Session: session,
		Role: "controlling", Password: user.UUID, Lifetime: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if _, err := left.StartPreshared(ctx, "7", session, remote.Description(), &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 443}); err == nil {
		t.Fatal("跨作用域描述被接受")
	}
	if len(left.OnlineIPs()) != 0 || liveSessionsOf(left) != 0 {
		t.Fatal("非法描述登记了在线设备或会话")
	}
	if err := left.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := left.PreparePreshared(ctx, "7", strings.Repeat("03", 16), "controlled", time.Minute); err == nil {
		t.Fatal("关闭后仍发布描述")
	}
}

func TestFrawPresharedSharesDynamicBudget(t *testing.T) {
	a, network := newFrawPresharedAdapter(t, "public-budget-fixture")
	if err := a.AddUsers([]core.User{{ID: 7, UUID: "public-budget-user"}}); err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	// 用真实动态Peer占127个名额，不用另一套预共享计数替代全局预算。
	for range 127 {
		p, err := frawwire.NewPeer(t.Context(), frawwire.PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow})
		if err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.peers[p] = struct{}{}
		a.mu.Unlock()
	}
	if _, err := a.PreparePreshared(t.Context(), "7", fmt.Sprintf("%032x", 1), "controlled", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PreparePreshared(t.Context(), "7", fmt.Sprintf("%032x", 2), "controlled", time.Minute); err == nil {
		t.Fatal("动态与预共享分别占128名额，绕过总上限")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
}

func newFrawPresharedAdapter(t *testing.T, tag string) (*frawAdapter, transport.Net) {
	t.Helper()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", testXHTTPServerTLSConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	spec := InboundSpec{Config: core.InboundConfig{Tag: tag, Protocol: "fraw", Port: 443}}
	value, err := newFrawAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*frawAdapter)
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	if err := a.startOn(t.Context(), spec, AdapterHooks{DataPlane: flessLivePlane{}}, listener, network, allow, allow); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a, network
}

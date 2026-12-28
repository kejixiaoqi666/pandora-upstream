package frawwire

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

func lifecyclePeer(t *testing.T) *Peer {
	t.Helper()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	peer, err := NewPeer(t.Context(), PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	return peer
}

func TestPeerWaitConnectedCancelAndClose(t *testing.T) {
	peer := lifecyclePeer(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := peer.WaitConnected(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("未建立会话的等待取消=%v", err)
	}
	result := make(chan error, 1)
	go func() { result <- peer.WaitConnected(t.Context()) }()
	_ = peer.Close()
	select {
	case err := <-result:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("关闭后的等待=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("关闭未打断等待连接")
	}
}

func TestPeerCanceledOpenReturnsReservation(t *testing.T) {
	peer := lifecyclePeer(t)
	for range 70 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		_, err := peer.Open(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("等待协商的取消=%v", err)
		}
		peer.mu.Lock()
		n := len(peer.pending) + len(peer.channels)
		peer.mu.Unlock()
		if n != 0 {
			t.Fatalf("取消后遗留%d个名额", n)
		}
	}
}

func TestPeerReservationLimitAndClosed(t *testing.T) {
	peer := lifecyclePeer(t)
	var pending []*webrtc.DataChannel
	for range 64 {
		dc, err := peer.pc.CreateDataChannel("stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !peer.reserve(dc) {
			t.Fatal("名额未满被拒绝")
		}
		pending = append(pending, dc)
	}
	dc, err := peer.pc.CreateDataChannel("stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Close()
	if peer.reserve(dc) {
		t.Fatal("超过64条未开通道仍允许占用名额")
	}
	for _, dc := range pending {
		_ = dc.Close()
		peer.releasePending(dc)
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Open(t.Context()); err == nil {
		t.Fatal("关闭后仍能创建通道")
	}
}

// 新建的会话在时限内没连上就自己关掉：Done 关闭，之后 WaitConnected 报 net.ErrClosed，不报已连接。
// 时限调成 150ms，不等真的 15 秒。
func TestPeerUnnegotiatedSessionExpires(t *testing.T) {
	const timeout = 150 * time.Millisecond
	old := unnegotiatedTimeout
	if old != 15*time.Second { // 下面调小了时限，缺省值只能在这里钉住
		t.Fatalf("未协商会话的缺省时限是 %v，应为 15 秒", old)
	}
	unnegotiatedTimeout = timeout
	t.Cleanup(func() { unnegotiatedTimeout = old })

	start := time.Now()
	peer := lifecyclePeer(t)
	waited := make(chan error, 1)
	go func() { waited <- peer.WaitConnected(t.Context()) }()
	select {
	case <-peer.Done():
	case <-time.After(timeout + 5*time.Second):
		t.Fatal("未协商的会话到时限没有回收")
	}
	if elapsed := time.Since(start); elapsed < timeout {
		t.Fatalf("时限 %v，会话 %v 就被关了", timeout, elapsed)
	}
	select {
	case err := <-waited:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("回收前开始的等待=%v，应为 net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("回收没有打断等待连接")
	}
	if err := peer.WaitConnected(t.Context()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("回收后的等待=%v，应为 net.ErrClosed", err)
	}
}

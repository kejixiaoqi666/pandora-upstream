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

func TestPeerUnnegotiatedSessionExpires(t *testing.T) {
	peer := lifecyclePeer(t)
	select {
	case <-peer.Done():
	case <-time.After(17 * time.Second):
		t.Fatal("未协商会话超过15秒仍未回收")
	}
	if err := peer.WaitConnected(t.Context()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("超时会话被报告为已连接：%v", err)
	}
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

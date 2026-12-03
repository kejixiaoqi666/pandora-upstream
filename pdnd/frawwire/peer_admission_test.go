package frawwire

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestPeerFullAndClosedDoNotConstructChannels(t *testing.T) {
	for _, state := range []string{"full", "closed"} {
		t.Run(state, func(t *testing.T) {
			peer := lifecyclePeer(t)
			if state == "full" {
				for range 64 {
					dc, err := peer.pc.CreateDataChannel("stream", nil)
					if err != nil || !peer.reserve(dc) {
						t.Fatal("无法填满测试名额：", err)
					}
				}
			} else {
				_ = peer.Close()
			}
			var constructed atomic.Int32
			original := peer.newChannel
			peer.newChannel = func() (*webrtc.DataChannel, error) {
				constructed.Add(1)
				return original()
			}
			for range 8 {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				_, err := peer.Open(ctx)
				cancel()
				if err == nil {
					t.Fatal("满额或关闭后仍打开通道")
				}
			}
			if got := constructed.Load(); got != 0 {
				t.Fatalf("准入前已构造%d个上游DataChannel，拒绝仍积累Pion历史状态", got)
			}
		})
	}
}

func TestPeerConcurrentConstructionSharesIncomingLimit(t *testing.T) {
	peer := lifecyclePeer(t)
	entered := make(chan struct{}, 64)
	release := make(chan struct{})
	defer close(release)
	peer.newChannel = func() (*webrtc.DataChannel, error) {
		entered <- struct{}{}
		<-release
		return nil, net.ErrClosed
	}
	done := make(chan error, 64)
	for range 64 {
		go func() { _, err := peer.Open(t.Context()); done <- err }()
	}
	for range 64 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("64个构造没有占满预留名额")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := peer.Open(ctx); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("第65个构造未立即拒绝：%v", err)
	}
	dc, err := peer.pc.CreateDataChannel("stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Close()
	if peer.reserve(dc) {
		t.Fatal("入站名额忽略64个正在构造的出站通道")
	}
	// 释放构造后必须归还opening；不关闭Peer来掩盖计数错误。
	for range 64 {
		release <- struct{}{}
	}
	for range 64 {
		if err := <-done; err == nil {
			t.Fatal("构造失败却发布了通道")
		}
	}
	peer.mu.Lock()
	opening, pending, active := peer.opening, len(peer.pending), len(peer.channels)
	peer.mu.Unlock()
	if opening != 0 || pending != 0 || active != 0 {
		t.Fatalf("构造失败后名额=%d/%d/%d", opening, pending, active)
	}
}

func TestPeerCloseWaitsForChannelConstruction(t *testing.T) {
	peer := lifecyclePeer(t)
	entered, release := make(chan struct{}), make(chan struct{})
	peer.newChannel = func() (*webrtc.DataChannel, error) {
		close(entered)
		<-release
		return nil, net.ErrClosed
	}
	done := make(chan error, 1)
	go func() { _, err := peer.Open(t.Context()); done <- err }()
	<-entered
	closed := make(chan struct{})
	go func() { _ = peer.Close(); close(closed) }()
	select {
	case <-closed:
		close(release)
		t.Fatalf("Close在DataChannel构造仍在途时提前返回（Open 返回 %v）", <-done)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("构造退出后Close没有收尾")
	}
	if err := <-done; err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("关闭期间仍发布通道或仅等请求到期：", err)
	}
}

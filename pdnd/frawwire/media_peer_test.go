package frawwire

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/transport/v5/stdnet"
)

func mediaPair(t *testing.T, ctx context.Context, handle func(context.Context, net.Conn)) (client, server *Peer, offer string) {
	t.Helper()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	server, err = NewPeer(ctx, PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow, Handle: handle, Media: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client, err = NewPeer(ctx, PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow, Media: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	offer, err = client.Offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := server.Answer(ctx, offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyAnswer(answer); err != nil {
		t.Fatal(err)
	}
	return client, server, offer
}

// 媒体模式：SDP 只有一条 VP8 视频，没有 DataChannel；多条并发通道的字节经 SRTP 视频包往返不丢不乱。
func TestMediaPeerCarriesStreams(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, server, offer := mediaPair(t, ctx, func(_ context.Context, c net.Conn) { _, _ = io.Copy(c, c) })
	if !strings.Contains(offer, "m=video") || !strings.Contains(offer, "VP8/90000") || strings.Contains(offer, "m=application") || strings.Contains(offer, "webrtc-datachannel") {
		t.Fatalf("媒体模式 SDP 形状不对:\n%s", offer)
	}
	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			stream, err := client.Open(ctx)
			if err != nil {
				errs <- err
				return
			}
			defer stream.Close()
			_ = stream.SetDeadline(time.Now().Add(20 * time.Second))
			payload := make([]byte, 128<<10)
			_, _ = rand.Read(payload)
			go func() { _, _ = stream.Write(payload) }()
			got := make([]byte, len(payload))
			if _, err := io.ReadFull(stream, got); err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(got, payload) {
				errs <- io.ErrUnexpectedEOF
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// SCTP 只有 mediaConn 一条出路；两端都收到过对端视频轨，说明字节确实走的是 RTP。
	if !client.media.remote.Load() || !server.media.remote.Load() {
		t.Fatal("没有收到对端视频轨")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Open(ctx); err == nil {
		t.Fatal("关闭后仍能开流")
	}
	select {
	case <-server.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("对端关闭后服务端 Peer 未收尾")
	}
	_ = server.Close()
}

// 关联被对端终止后整条会话结束（客户端据此重建），不留连得上却开不了通道的僵尸 Peer。
func TestMediaPeerEndsWhenAssociationAborts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, server, _ := mediaPair(t, ctx, func(_ context.Context, c net.Conn) { _, _ = io.Copy(c, c) })
	stream, err := client.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.Close()
	server.mu.Lock()
	assoc := server.media.assoc
	server.mu.Unlock()
	assoc.Abort("public-abort-fixture")
	select {
	case <-client.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("关联被终止后客户端 Peer 没有结束")
	}
	select {
	case <-server.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("关联被终止后服务端 Peer 没有结束")
	}
}

// 两端模式不一致时协商失败，不悄悄回落到另一种承载。
func TestMediaModeMismatchRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	echo := func(_ context.Context, c net.Conn) { _, _ = io.Copy(c, c) }
	newPeer := func(media bool, handle func(context.Context, net.Conn)) *Peer {
		p, err := NewPeer(ctx, PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow, Handle: handle, Media: media})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		return p
	}
	mediaOffer, err := newPeer(true, nil).Offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newPeer(false, echo).Answer(ctx, mediaOffer); err == nil {
		t.Fatal("DataChannel 服务端接受了媒体 offer")
	}
	channelOffer, err := newPeer(false, nil).Offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newPeer(true, echo).Answer(ctx, channelOffer); err == nil {
		t.Fatal("媒体服务端接受了 DataChannel offer")
	}
	if _, err := PreparePreshared(ctx, PresharedOptions{PeerOptions: PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow, Media: true}, Password: "p", Scope: strings.Repeat("ab", 16), User: "u", Role: "controlling", Lifetime: time.Minute}); err == nil {
		t.Fatal("预共享路径接受了媒体模式")
	}
}

// 填充包（N 位）与过短载荷不交给 SCTP；正常包去掉 1 字节描述符。
func TestMediaConnDeliver(t *testing.T) {
	c := &mediaConn{in: make(chan []byte, 4)}
	c.deliver([]byte{vp8DescPadding})
	c.deliver([]byte{vp8DescPadding, 1, 2, 3})
	c.deliver([]byte{vp8DescStart})
	c.deliver([]byte{vp8DescStart, 9, 8, 7})
	c.deliver([]byte{0, 6})
	if len(c.in) != 2 || !bytes.Equal(<-c.in, []byte{9, 8, 7}) || !bytes.Equal(<-c.in, []byte{6}) {
		t.Fatal("媒体载荷拆包不对")
	}
}

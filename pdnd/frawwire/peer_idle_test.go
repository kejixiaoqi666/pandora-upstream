package frawwire

import (
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/transport/v5/stdnet"
)

// idlePair 建一对已连通的 Peer（服务端回声），两端各自的空闲回收时长分开给。
func idlePair(t *testing.T, ctx context.Context, media bool, clientIdle, serverIdle time.Duration) (client, server *Peer) {
	t.Helper()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	echo := func(_ context.Context, c net.Conn) { _, _ = io.Copy(c, c) }
	server, err = NewPeer(ctx, PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow, Handle: echo, Media: media, IdleTimeout: serverIdle})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client, err = NewPeer(ctx, PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow, Media: media, IdleTimeout: clientIdle})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	offer, err := client.Offer(ctx)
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
	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	return client, server
}

func roundTrip(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte("idle-fixture")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("idle-fixture"))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "idle-fixture" {
		t.Fatalf("回声=%q err=%v", got, err)
	}
}

func alive(p *Peer) bool {
	select {
	case <-p.Done():
		return false
	default:
		return true
	}
}

// 通道开着时不回收；最后一条通道关闭后空闲满时长就关闭 Peer。两种承载都一样。
func TestPeerIdleReclaim(t *testing.T) {
	for _, media := range []bool{false, true} {
		name := map[bool]string{false: "datachannel", true: "media"}[media]
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			const idle = 400 * time.Millisecond
			client, _ := idlePair(t, ctx, media, idle, 0)
			stream, err := client.Open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			roundTrip(t, stream)
			time.Sleep(3 * idle)
			if !alive(client) {
				t.Fatal("通道还开着就被回收")
			}
			roundTrip(t, stream)
			_ = stream.Close()
			select {
			case <-client.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("最后一条通道关闭后 Peer 没被回收")
			}
			if _, err := client.Open(ctx); err == nil {
				t.Fatal("回收后仍能开通道")
			}
		})
	}
}

// 服务端单独设回收也生效：客户端不回收（旧客户端）时，服务端到点关闭，客户端随之结束。
func TestPeerIdleReclaimServerSide(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, server := idlePair(t, ctx, false, 0, 400*time.Millisecond)
	stream, err := client.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, stream)
	_ = stream.Close()
	select {
	case <-server.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("服务端空闲 Peer 没被回收")
	}
	select {
	case <-client.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("服务端回收后客户端 Peer 没有结束")
	}
}

// 不设 IdleTimeout 时保持原行为：没有通道也不回收；关闭通道后重新开仍可用（计时被撤掉不残留）。
func TestPeerIdleDisabledAndReopen(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, _ := idlePair(t, ctx, false, 0, 0)
	time.Sleep(time.Second)
	if !alive(client) {
		t.Fatal("没设回收的 Peer 被关闭")
	}
	reuse, _ := idlePair(t, ctx, false, 600*time.Millisecond, 0)
	for range 3 {
		time.Sleep(300 * time.Millisecond)
		stream, err := reuse.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		roundTrip(t, stream)
		_ = stream.Close()
	}
	if !alive(reuse) {
		t.Fatal("空闲不满时长就被回收")
	}
}

// 媒体整形：空闲 1 秒后填充降到约 1fps；有数据立即发出并恢复 30fps 节拍。
func TestMediaPaceIdleDropsToOneFPS(t *testing.T) {
	var padding, data atomic.Int32
	c := newMediaConn(t.Context(), func(p *rtp.Packet) error {
		if p.Payload[0]&0x20 != 0 {
			padding.Add(1)
		} else {
			data.Add(1)
		}
		return nil
	})
	defer c.Close()
	time.Sleep(mediaIdleAfter + 300*time.Millisecond)
	before := padding.Load()
	if before < 15 {
		t.Fatalf("前 1 秒应按 30fps 补填充，只有 %d 个", before)
	}
	time.Sleep(3 * time.Second)
	if idle := padding.Load() - before; idle < 1 || idle > 5 {
		t.Fatalf("空闲 3 秒补了 %d 个填充，应约 3 个", idle)
	}
	if _, err := c.Write([]byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(100 * time.Millisecond)
	for data.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if data.Load() != 1 {
		t.Fatal("空闲时来的数据没有立即发出")
	}
	resumed := padding.Load()
	time.Sleep(500 * time.Millisecond)
	if got := padding.Load() - resumed; got < 8 {
		t.Fatalf("有数据后应恢复 30fps，500ms 只补了 %d 个", got)
	}
}

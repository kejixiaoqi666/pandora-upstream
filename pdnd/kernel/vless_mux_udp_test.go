package kernel

// VLESS mux（XUDP）UDP 子流：一条子流持有按目标复用的上游 socket，而不是每包新建。

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// closeCountConn 数上游 socket 被关了几次。
type closeCountConn struct {
	net.PacketConn
	closed *atomic.Int64
	once   atomic.Bool
}

func (c *closeCountConn) Close() error {
	if c.once.CompareAndSwap(false, true) {
		c.closed.Add(1)
	}
	return c.PacketConn.Close()
}

// muxUDPPlane 记 ListenUDP 次数与上游 socket 的关闭次数。
type muxUDPPlane struct {
	vlessUDPTestPlane
	listens atomic.Int64
	closed  atomic.Int64
}

func (p *muxUDPPlane) ListenUDP(ctx context.Context, meta route.Meta, destination M.Socksaddr) (net.PacketConn, error) {
	p.listens.Add(1)
	conn, err := p.vlessUDPTestPlane.ListenUDP(ctx, meta, destination)
	if err != nil {
		return nil, err
	}
	return &closeCountConn{PacketConn: conn, closed: &p.closed}, nil
}

type muxUDPHarness struct {
	t       *testing.T
	adapter *vlessAdapter
	plane   *muxUDPPlane
	client  net.Conn
	done    chan error
}

func newMuxUDPHarness(t *testing.T) *muxUDPHarness {
	t.Helper()
	plane := &muxUDPPlane{}
	adapter := &vlessAdapter{users: make(map[string]core.User), plane: plane}
	client, server := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	h := &muxUDPHarness{t: t, adapter: adapter, plane: plane, client: client, done: make(chan error, 1)}
	t.Cleanup(func() {
		cancel()
		_ = client.Close()
		_ = server.Close()
	})
	go func() {
		if _, err := server.Write([]byte{vlessVersion, 0}); err != nil {
			h.done <- err
			return
		}
		h.done <- adapter.handleVLESSMux(ctx, server, core.User{ID: 9001, UUID: "vless-mux-udp-test"}, nil, "127.0.0.1")
	}()
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))
	var response [2]byte
	if _, err := io.ReadFull(client, response[:]); err != nil {
		t.Fatal(err)
	}
	return h
}

// send 写一个带目标地址的 UDP 数据帧（XUDP：每包带地址）。
func (h *muxUDPHarness) send(id uint16, status byte, dest M.Socksaddr, payload []byte) {
	h.t.Helper()
	var meta bytes.Buffer
	meta.WriteByte(vlessMuxNetworkUDP)
	if err := vmessAddressSerializer.WriteAddrPort(&meta, dest); err != nil {
		h.t.Fatal(err)
	}
	var frame bytes.Buffer
	var header [6]byte
	binary.BigEndian.PutUint16(header[0:2], uint16(meta.Len()+4))
	binary.BigEndian.PutUint16(header[2:4], id)
	header[4], header[5] = status, vlessMuxOptionData
	frame.Write(header[:])
	frame.Write(meta.Bytes())
	var length [2]byte
	binary.BigEndian.PutUint16(length[:], uint16(len(payload)))
	frame.Write(length[:])
	frame.Write(payload)
	if _, err := h.client.Write(frame.Bytes()); err != nil {
		h.t.Fatal(err)
	}
}

// recv 读下一个 UDP 数据帧，返回子流 id、来源地址与负载。
func (h *muxUDPHarness) recv() (uint16, M.Socksaddr, []byte) {
	h.t.Helper()
	id, status, option, network, dest, err := readVLESSMuxHeader(h.client)
	if err != nil {
		h.t.Fatal(err)
	}
	if status != vlessMuxStatusKeep || option&vlessMuxOptionData == 0 || network != vlessMuxNetworkUDP {
		h.t.Fatalf("下行帧 status=%d option=%d network=%d", status, option, network)
	}
	data, _, err := readVLESSMuxData(h.client, dest)
	if err != nil {
		h.t.Fatal(err)
	}
	return id, dest, data
}

func udpEchoServer(t *testing.T, replies int) (*net.UDPConn, M.Socksaddr) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			for i := 0; i < replies; i++ {
				_, _ = conn.WriteToUDP(buf[:n], addr)
			}
		}
	}()
	return conn, M.ParseSocksaddrHostPort("127.0.0.1", uint16(conn.LocalAddr().(*net.UDPAddr).Port))
}

// 一个请求对应多个回包（QUIC、STUN、游戏）：每个回包都要回给客户端。
// 旧实现每包读一个回包就关上游，第二个回包起丢。
func TestVLESSMuxUDPMultipleRepliesPerRequest(t *testing.T) {
	_, dest := udpEchoServer(t, 3)
	h := newMuxUDPHarness(t)
	h.send(7, vlessMuxStatusNew, dest, []byte("ping"))
	for i := 0; i < 3; i++ {
		id, from, data := h.recv()
		if id != 7 || string(data) != "ping" || from.Port != dest.Port {
			t.Fatalf("回包 %d: id=%d from=%v data=%q", i, id, from, data)
		}
	}
}

// 同一条子流、同一目标的所有包共用一个上游 socket，不随包数增长；
// 收完回包后上游仍在，下一个包不重新建。
func TestVLESSMuxUDPReusesUpstreamPerDestination(t *testing.T) {
	_, dest := udpEchoServer(t, 1)
	h := newMuxUDPHarness(t)
	h.send(7, vlessMuxStatusNew, dest, []byte("p0"))
	h.recv()
	for i := 1; i < 50; i++ {
		h.send(7, vlessMuxStatusKeep, dest, []byte("p"))
		if _, _, data := h.recv(); string(data) != "p" {
			t.Fatalf("包 %d 回声=%q", i, data)
		}
	}
	if n := h.plane.listens.Load(); n != 1 {
		t.Fatalf("50 个包建了 %d 个上游 socket，期望 1", n)
	}
	if n := h.plane.closed.Load(); n != 0 {
		t.Fatalf("流还在，上游被关了 %d 次", n)
	}
}

// 只发不回的单向流不能每包占一个 socket / goroutine（旧实现每包挂 2 秒）。
func TestVLESSMuxUDPSendOnlyDoesNotAccumulate(t *testing.T) {
	silent, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	dest := M.ParseSocksaddrHostPort("127.0.0.1", uint16(silent.LocalAddr().(*net.UDPAddr).Port))
	h := newMuxUDPHarness(t)
	before := runtime.NumGoroutine()
	h.send(7, vlessMuxStatusNew, dest, []byte("x"))
	for i := 0; i < 300; i++ {
		h.send(7, vlessMuxStatusKeep, dest, []byte("x"))
	}
	time.Sleep(200 * time.Millisecond)
	if n := h.plane.listens.Load(); n != 1 {
		t.Fatalf("301 个无回包的包建了 %d 个上游 socket，期望 1", n)
	}
	if grown := runtime.NumGoroutine() - before; grown > 10 {
		t.Fatalf("goroutine 增加了 %d 个，疑似每包一个", grown)
	}
}

// 子流结束（End 帧）与外层连接断开都要关上游并归还会话名额。
func TestVLESSMuxUDPEndAndDisconnectReleaseUpstreams(t *testing.T) {
	_, dest := udpEchoServer(t, 1)
	h := newMuxUDPHarness(t)
	h.send(1, vlessMuxStatusNew, dest, []byte("a"))
	h.recv()
	h.send(2, vlessMuxStatusNew, dest, []byte("b"))
	h.recv()
	if n := h.plane.listens.Load(); n != 2 {
		t.Fatalf("两条子流应各一个上游，实际 %d", n)
	}
	// 子流 1 结束：只关它的上游
	var end [6]byte
	binary.BigEndian.PutUint16(end[0:2], 4)
	binary.BigEndian.PutUint16(end[2:4], 1)
	end[4] = vlessMuxStatusEnd
	if _, err := h.client.Write(end[:]); err != nil {
		t.Fatal(err)
	}
	muxWaitUntil(t, "子流 1 的上游被关", func() bool { return h.plane.closed.Load() == 1 })
	// 外层连接断开：剩下的也关，名额清零
	_ = h.client.Close()
	muxWaitUntil(t, "外层断开后全部上游被关", func() bool { return h.plane.closed.Load() == 2 })
	select {
	case err := <-h.done:
		if err != nil {
			t.Fatalf("handleVLESSMux 在外层断开后返回错误：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handleVLESSMux 没有在外层断开后退出")
	}
	h.adapter.muxUDP.mu.Lock()
	left := len(h.adapter.muxUDP.byUser)
	h.adapter.muxUDP.mu.Unlock()
	if left != 0 {
		t.Fatalf("会话名额没有归还，剩余用户数 %d", left)
	}
}

// 目标数受每用户 UDP 会话名额限制：超出的新目标丢包，已有目标照常。
func TestVLESSMuxUDPTargetLimit(t *testing.T) {
	_, d1 := udpEchoServer(t, 1)
	_, d2 := udpEchoServer(t, 1)
	_, d3 := udpEchoServer(t, 1)
	h := newMuxUDPHarness(t)
	h.adapter.muxUDP.limit = 2
	h.send(7, vlessMuxStatusNew, d1, []byte("1"))
	h.recv()
	h.send(7, vlessMuxStatusKeep, d2, []byte("2"))
	h.recv()
	h.send(7, vlessMuxStatusKeep, d3, []byte("3")) // 第三个目标：名额用完，丢
	h.send(7, vlessMuxStatusKeep, d1, []byte("again"))
	if _, from, data := h.recv(); string(data) != "again" || from.Port != d1.Port {
		t.Fatalf("已有目标应照常往返，得到 from=%v data=%q", from, data)
	}
	if n := h.plane.listens.Load(); n != 2 {
		t.Fatalf("上游数=%d，期望 2", n)
	}
}

func muxWaitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

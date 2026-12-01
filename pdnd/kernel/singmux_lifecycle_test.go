package kernel

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// untrackedSingMux 给只测转发、不测入站生命周期的用例：每条子流一个用完即弃的 wg。
func untrackedSingMux() *sync.WaitGroup {
	wg := new(sync.WaitGroup)
	wg.Add(1)
	return wg
}

// singMuxTestInbound 是适配器里给 singMuxTrack 的那三样，用例自己关。
type singMuxTestInbound struct {
	mu     sync.RWMutex
	closed bool
	wg     sync.WaitGroup
}

func (in *singMuxTestInbound) close() {
	in.mu.Lock()
	in.closed = true
	in.mu.Unlock()
}

// waitDone 报告 wg 在 d 内能不能等完。
func (in *singMuxTestInbound) waitDone(d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		in.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// sing-mux 用裸 go 起子流。子流要进入站的 wg：入站关停、换代时 Close 等到它收尾，
// stashRetiredTraffic 取到的才是最终流量；入站关了之后来的子流直接拒绝。
func TestSingMuxSubStreamTrackedByInboundWG(t *testing.T) {
	var in singMuxTestInbound
	var sessions userSessions
	user := core.User{ID: 7304, UUID: "singmux-wg-fixture"}
	outer := sessions.open(user, sessions.epoch())
	defer outer.close()
	upstreamEnd, upstream := net.Pipe()
	defer upstreamEnd.Close()
	h := &singMuxHandler{env: singMuxEnv{protocol: "vless", plane: singMuxPipePlane{upstream: upstream}, track: singMuxTrack(&in.mu, &in.closed, &in.wg)}, user: user, sess: outer}
	clientEnd, sub := net.Pipe()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		h.NewConnectionEx(context.Background(), sub, M.Socksaddr{}, M.ParseSocksaddr("192.0.2.1:80"), nil)
	}()
	go func() { _, _ = clientEnd.Write([]byte("ping")) }()
	_ = upstreamEnd.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(upstreamEnd, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	in.close()
	if in.waitDone(200 * time.Millisecond) {
		t.Fatal("子流还在转发，入站的 wg 却已经等完了")
	}
	_ = clientEnd.Close()
	if !in.waitDone(3 * time.Second) {
		t.Fatal("子流结束后入站的 wg 3 秒内没等完")
	}
	<-returned

	// 入站已关：新子流不拨号、直接关掉。
	late, lateSub := net.Pipe()
	defer late.Close()
	h.env.plane = singMuxPanicPlane{t: t}
	h.NewConnectionEx(context.Background(), lateSub, M.Socksaddr{}, M.ParseSocksaddr("192.0.2.1:80"), nil)
	_ = late.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := late.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("入站关了之后来的子流没被关掉：%v", err)
	}
}

// singMuxPanicPlane 一拨号就 panic，模拟路由、出站里的缺陷；t 非空时用作「不该拨号」的断言。
type singMuxPanicPlane struct{ t *testing.T }

func (p singMuxPanicPlane) DialTCP(context.Context, route.Meta, M.Socksaddr) (net.Conn, error) {
	if p.t != nil {
		p.t.Error("入站已关，不该再拨号")
	}
	panic("用例：拨号 panic")
}

func (p singMuxPanicPlane) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	panic("用例：开 UDP panic")
}

// 子流里的 panic 只断这一条子流：不带崩进程，子流被关，入站的 wg 照样归还。
func TestSingMuxSubStreamPanicRecovered(t *testing.T) {
	var in singMuxTestInbound
	var sessions userSessions
	user := core.User{ID: 7305, UUID: "singmux-panic-fixture"}
	outer := sessions.open(user, sessions.epoch())
	defer outer.close()
	h := &singMuxHandler{env: singMuxEnv{protocol: "vless", plane: singMuxPanicPlane{}, udpQuota: &udpSessionQuota{}, track: singMuxTrack(&in.mu, &in.closed, &in.wg)}, user: user, sess: outer}
	before := connHandlerPanics.Load()

	clientEnd, sub := net.Pipe()
	defer clientEnd.Close()
	h.NewConnectionEx(context.Background(), sub, M.Socksaddr{}, M.ParseSocksaddr("192.0.2.1:80"), nil)
	_ = clientEnd.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := clientEnd.Read(make([]byte, 1)); err == nil {
		t.Fatal("TCP 子流 panic 之后没被关掉")
	}

	// UDP 子流：panic 发生在喂包的 goroutine 里（路由要开上游时）。
	conn := newSingMuxFakePacketConn()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		h.NewPacketConnectionEx(context.Background(), conn, M.Socksaddr{}, M.Socksaddr{}, nil)
	}()
	conn.in <- singMuxFakePacket{dest: M.ParseSocksaddr("127.0.0.1:53"), data: []byte("boom")}
	select {
	case <-returned:
	case <-time.After(3 * time.Second):
		t.Fatal("UDP 子流 panic 之后 3 秒内没有收尾")
	}
	if got := connHandlerPanics.Load() - before; got != 2 {
		t.Fatalf("兜住的 panic %d 次，期望 2", got)
	}
	if !in.waitDone(time.Second) {
		t.Fatal("子流 panic 之后入站的 wg 没归还")
	}
	if refs := userCounterRefs(&sessions, user.ID); refs != 1 {
		t.Fatalf("panic 之后子流占的计数器没还回去：refs=%d（只该剩外层会话那 1 个）", refs)
	}
}

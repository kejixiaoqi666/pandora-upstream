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
	"github.com/sagernet/sing/common/buf"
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

// sing-mux 用裸 go 起子流。子流要进入站的 wg：Close 等到它收尾才返回（关停、换代经
// closeAdapterBounded 至多等 3 秒），之后的快照晚于子流的计数；入站关了之后来的子流直接拒绝。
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
	quota := &udpSessionQuota{}
	h := &singMuxHandler{env: singMuxEnv{protocol: "vless", plane: singMuxPanicPlane{}, udpQuota: quota, track: singMuxTrack(&in.mu, &in.closed, &in.wg)}, user: user, sess: outer}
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
	// 开上游时 panic：名额已占、目标还没进表，要在退出时还。
	if n := udpQuotaUsed(quota, user.ID); n != 0 {
		t.Fatalf("开上游 panic 之后 UDP 名额还占着 %d 个", n)
	}
}

func udpQuotaUsed(q *udpSessionQuota, userID int64) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.byUser[userID]
}

// singMuxGatedUpstream 是 UDP 子流的上游 socket：WriteTo 先关 entered 报到，等 release 关了再返回写满；
// ReadFrom 回 replies 里的包。
type singMuxGatedUpstream struct {
	entered, release, closed chan struct{}
	enterOnce, closeOnce     sync.Once
	replies                  chan []byte
}

func newSingMuxGatedUpstream() *singMuxGatedUpstream {
	return &singMuxGatedUpstream{entered: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{}), replies: make(chan []byte, 1)}
}

func (u *singMuxGatedUpstream) WriteTo(p []byte, _ net.Addr) (int, error) {
	u.enterOnce.Do(func() { close(u.entered) })
	<-u.release
	return len(p), nil
}

func (u *singMuxGatedUpstream) ReadFrom(p []byte) (int, net.Addr, error) {
	select {
	case r := <-u.replies:
		return copy(p, r), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53}, nil
	case <-u.closed:
		return 0, nil, net.ErrClosed
	}
}

func (u *singMuxGatedUpstream) Close() error {
	u.closeOnce.Do(func() { close(u.closed) })
	return nil
}

func (u *singMuxGatedUpstream) LocalAddr() net.Addr              { return &net.UDPAddr{} }
func (u *singMuxGatedUpstream) SetDeadline(time.Time) error      { return nil }
func (u *singMuxGatedUpstream) SetReadDeadline(time.Time) error  { return nil }
func (u *singMuxGatedUpstream) SetWriteDeadline(time.Time) error { return nil }

type singMuxGatedPlane struct{ up *singMuxGatedUpstream }

func (singMuxGatedPlane) DialTCP(context.Context, route.Meta, M.Socksaddr) (net.Conn, error) {
	return nil, errors.New("用例只开 UDP")
}

func (p singMuxGatedPlane) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	return p.up, nil
}

// singMuxPanicWriteConn 是一写回客户端就 panic 的子流（sing-mux 那一侧的缺陷）。
type singMuxPanicWriteConn struct {
	*singMuxFakePacketConn
	wrote chan struct{}
}

func (c *singMuxPanicWriteConn) WriteTo([]byte, net.Addr) (int, error) {
	close(c.wrote)
	panic("用例：下行回写 panic")
}

func (c *singMuxPanicWriteConn) WritePacket(*buf.Buffer, M.Socksaddr) error {
	close(c.wrote)
	panic("用例：下行回写 panic")
}

// UDP 子流下行回写 panic 时，喂包协程可能正卡在写上游：要先等它退场，再还计数器、
// 再出入站的 wg。否则外层注销、快照之后它才做完 Add，这一包上行就丢了，wg 也早早归零。
func TestSingMuxUDPDownlinkPanicWaitsFeed(t *testing.T) {
	var in singMuxTestInbound
	var sessions userSessions
	user := core.User{ID: 7306, UUID: "singmux-down-panic-fixture"}
	outer := sessions.open(user, sessions.epoch())
	up := newSingMuxGatedUpstream()
	quota := &udpSessionQuota{}
	h := &singMuxHandler{env: singMuxEnv{protocol: "vless", plane: singMuxGatedPlane{up: up}, udpQuota: quota, track: singMuxTrack(&in.mu, &in.closed, &in.wg)}, user: user, sess: outer}
	conn := &singMuxPanicWriteConn{singMuxFakePacketConn: newSingMuxFakePacketConn(), wrote: make(chan struct{})}
	before := connHandlerPanics.Load()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		h.NewPacketConnectionEx(context.Background(), conn, M.Socksaddr{}, M.Socksaddr{}, nil)
	}()
	released := false
	release := func() {
		if !released {
			released = true
			close(up.release)
		}
	}
	defer release()
	wait := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("3 秒内没有%s", what)
		}
	}
	conn.in <- singMuxFakePacket{dest: M.ParseSocksaddr("127.0.0.1:53"), data: []byte("ping")}
	wait(up.entered, "写到上游")
	up.replies <- []byte("reply")
	wait(conn.wrote, "回写客户端")
	// 下行已 panic，喂包协程还卡在写上游。外层注销、快照（改前这次就把计数器删了）。
	outer.close()
	first := sessions.snapshot()
	if in.waitDone(200 * time.Millisecond) {
		t.Fatal("喂包协程还在写上游，入站的 wg 却已经等完了")
	}
	release()
	wait(returned, "收尾")
	if !in.waitDone(time.Second) {
		t.Fatal("子流收尾后入站的 wg 没归还")
	}
	up1, down1 := sumTraffic(first)
	up2, down2 := sumTraffic(sessions.snapshot())
	if up, down := up1+up2, down1+down2; up != int64(len("ping")) || down != int64(len("reply")) {
		t.Fatalf("下行 panic 时在途的上行没记上：上行 %d 下行 %d，期望 4 / 5", up, down)
	}
	if got := connHandlerPanics.Load() - before; got != 1 {
		t.Fatalf("兜住的 panic %d 次，期望 1", got)
	}
	if refs := userCounterRefs(&sessions, user.ID); refs != 0 {
		t.Fatalf("子流收尾后计数器 refs=%d，期望 0", refs)
	}
	if n := udpQuotaUsed(quota, user.ID); n != 0 {
		t.Fatalf("子流收尾后 UDP 名额还占着 %d 个", n)
	}
}

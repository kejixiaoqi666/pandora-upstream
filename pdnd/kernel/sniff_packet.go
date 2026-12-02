package kernel

import (
	"context"
	"net"
	"os"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/route"
	"github.com/aegispanel/nodeagent/sniff"
	M "github.com/sagernet/sing/common/metadata"
)

// UDP 的按需嗅探（批 1d-2）：与 sniffConn 同一思路，routedDataPlane.ListenUDP 在规则用得上时
// 返回 sniffPacketConn，先攒客户端发出的头几个包认 QUIC Initial 里的 SNI，再按结果选出站、建上游，
// 把攒的包按原目标发出去。第一个包不是 QUIC 就立即建上游（DNS、游戏等几乎不多等）；
// ClientHello 跨包时最多等嗅探超时。嗅探结果只用于选出站和访问留证，不改发包目标。
//
// 上游定下来之后，hy2 / SS 的转发经 sniffedUpstream 换成真上游，裸 socket 的批量收发照常可用。
// 会话里发往别的目标的包仍由 udpRouteGuard 按未嗅探的口径复查（建会话时的出站 tag）。

// sniffMaxPackets 是嗅探最多攒的包数：ClientHello 再大也装得进几个 Initial，再多不是正常的首批。
const sniffMaxPackets = 8

type sniffPacket struct {
	b    []byte
	addr net.Addr
}

type sniffPacketConn struct {
	plane *routedDataPlane
	rt    *Runtime
	meta  route.Meta
	dest  M.Socksaddr
	// ctx 与入站的 ctx 脱开取消（出站的 ctx 只管建立），Close 时取消，正在建的上游随之中止。
	ctx    context.Context
	cancel context.CancelFunc
	// release 还连接数名额（批 2a，可为 nil，可重复调）：上游建成后随租约还，没建成时在这里还。
	release func()
	ready   chan struct{} // 上游有了结果（成功、失败或已关闭）时关闭

	mu      sync.Mutex
	sniffer sniff.QUICSniffer
	pending []sniffPacket
	size    int
	up      net.PacketConn
	err     error
	settled bool
	closed  bool
	timer   *time.Timer
	// 建上游前设的截止时间；kick 在读截止时间变化时关闭，叫醒等上游的读。
	rd, wd time.Time
	kick   chan struct{}
}

func newSniffPacketConn(ctx context.Context, plane *routedDataPlane, rt *Runtime, meta route.Meta, dest M.Socksaddr, release func()) *sniffPacketConn {
	c := &sniffPacketConn{plane: plane, rt: rt, meta: meta, dest: dest, ready: make(chan struct{}), kick: make(chan struct{})}
	c.ctx, c.cancel = context.WithCancel(context.WithoutCancel(ctx))
	c.release = release
	c.mu.Lock()
	c.timer = time.AfterFunc(SniffTimeout(), c.onTimeout)
	c.mu.Unlock()
	return c
}

func (c *sniffPacketConn) onTimeout() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.settled {
		c.listenLocked(c.sniffer.Result())
	}
}

// listenLocked 按嗅探结果选出站、建上游并发出攒的包。调用方持有 mu。
func (c *sniffPacketConn) listenLocked(r sniff.Result) {
	c.timer.Stop()
	meta := c.meta
	meta.AppProtocol = r.Protocol
	if meta.Domain == "" {
		meta.Domain = r.Domain
	}
	ctx, cancel := context.WithTimeout(c.ctx, sniffDialTimeout)
	up, err := c.rt.ListenUDP(ctx, meta, c.dest)
	cancel()
	c.plane.recordAccess(c.rt, meta, c.dest, err != nil)
	if err == nil {
		// 攒的包照原样发；单包失败（目标不可达等）不影响会话，与直接转发时一样由上层看结果。
		for _, p := range c.pending {
			_, _ = up.WriteTo(p.b, p.addr)
		}
		if c.closed {
			_ = up.Close()
			err = net.ErrClosed
		}
	}
	c.pending, c.size = nil, 0
	if err == nil {
		if !c.rd.IsZero() {
			_ = up.SetReadDeadline(c.rd)
		}
		if !c.wd.IsZero() {
			_ = up.SetWriteDeadline(c.wd)
		}
		c.up = up
	} else {
		c.err = base.MarkConnError(base.ConnErrUpstream, err)
		c.giveBack()
	}
	c.settled = true
	close(c.ready)
}

func (c *sniffPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	c.mu.Lock()
	if c.settled {
		up, err := c.up, c.err
		c.mu.Unlock()
		if err != nil {
			return 0, err
		}
		return up.WriteTo(p, addr)
	}
	defer c.mu.Unlock()
	c.pending = append(c.pending, sniffPacket{b: append([]byte(nil), p...), addr: addr})
	c.size += len(p)
	r, done := c.sniffer.Add(p)
	if !done && len(c.pending) < sniffMaxPackets && c.size < sniff.MaxBytes {
		return len(p), nil
	}
	c.listenLocked(r)
	if c.err != nil {
		return 0, c.err
	}
	return len(p), nil
}

// await 等上游定下来。读截止时间到了返回超时错误（转发收尾靠设截止时间打断读），Close 立即打断。
func (c *sniffPacketConn) await() (net.PacketConn, error) {
	for {
		c.mu.Lock()
		if c.settled {
			up, err := c.up, c.err
			c.mu.Unlock()
			return up, err
		}
		rd, kick := c.rd, c.kick
		c.mu.Unlock()
		var expire <-chan time.Time
		if !rd.IsZero() {
			d := time.Until(rd)
			if d <= 0 {
				return nil, os.ErrDeadlineExceeded
			}
			t := time.NewTimer(d)
			expire = t.C
			defer t.Stop()
		}
		select {
		case <-c.ready:
		case <-c.ctx.Done():
			return nil, net.ErrClosed
		case <-expire:
			return nil, os.ErrDeadlineExceeded
		case <-kick:
		}
	}
}

func (c *sniffPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	up, err := c.await()
	if err != nil {
		return 0, nil, err
	}
	return up.ReadFrom(p)
}

func (c *sniffPacketConn) Close() error {
	c.cancel()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.pending = nil
	up := c.up
	if !c.settled {
		c.timer.Stop()
		c.err = net.ErrClosed
		c.settled = true
		close(c.ready)
		c.giveBack()
	}
	c.mu.Unlock()
	if up != nil {
		return up.Close()
	}
	return nil
}

func (c *sniffPacketConn) upstream() net.PacketConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.up
}

func (c *sniffPacketConn) LocalAddr() net.Addr {
	if up := c.upstream(); up != nil {
		return up.LocalAddr()
	}
	return &net.UDPAddr{}
}

func (c *sniffPacketConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

func (c *sniffPacketConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	up := c.up
	if up == nil {
		c.rd = t
		close(c.kick)
		c.kick = make(chan struct{})
	}
	c.mu.Unlock()
	if up != nil {
		return up.SetReadDeadline(t)
	}
	return nil
}

func (c *sniffPacketConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	up := c.up
	if up == nil {
		c.wd = t
	}
	c.mu.Unlock()
	if up != nil {
		return up.SetWriteDeadline(t)
	}
	return nil
}

// sniffedUpstream：conn 是嗅探中的 UDP 上游时，等它定下来并返回真上游（裸 socket、批量接口
// 照常可用）；不是时原样返回。等待中被截止时间或 Close 打断时返回错误。
func sniffedUpstream(conn net.PacketConn) (net.PacketConn, error) {
	s, ok := conn.(*sniffPacketConn)
	if !ok {
		return conn, nil
	}
	return s.await()
}

// giveBack 在上游没建成时还连接数名额。
func (c *sniffPacketConn) giveBack() {
	if c.release != nil {
		c.release()
	}
}

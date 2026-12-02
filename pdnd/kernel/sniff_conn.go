package kernel

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/route"
	"github.com/aegispanel/nodeagent/sniff"
	M "github.com/sagernet/sing/common/metadata"
)

// 按需嗅探（批 1d-1；UDP 的 QUIC 嗅探见 sniff_packet.go，批 1d-2）。
//
// 目标没有域名、而分流规则用得上域名或应用层协议时（route.Engine.NeedsSniff），
// routedDataPlane.DialTCP 不立即拨号，而是返回 sniffConn：客户端最先写来的字节先攒着，
// 认出 TLS SNI / HTTP Host / BitTorrent 后按嗅探结果选出站、拨号，再把攒的字节写出去。
// 嗅探结果只用于选出站和访问留证，拨的仍是客户端给的目标地址。
//
// 服务端先说话的协议（SMTP、SSH 等）客户端不先发数据：等满嗅探超时就按原信息拨号。
// 代价：拨号推迟到首批数据之后，拨号失败不能再在入站握手阶段回给客户端（SOCKS 回不了
// 失败码等），表现为连接建立后立即断开。只有规则用得上时才走这里。

// DefaultSniffTimeout 是等客户端首批数据的默认上限（runtime.sniff_timeout_ms）。
const DefaultSniffTimeout = 300 * time.Millisecond

// sniffDialTimeout 是嗅探后拨号的上限：入站给的 ctx 可能在 DialTCP 返回后就取消（fraw），
// 拨号用的是脱开它的 ctx，超时在这里补上。
const sniffDialTimeout = 15 * time.Second

var sniffTimeout atomic.Int64

func init() { sniffTimeout.Store(int64(DefaultSniffTimeout)) }

// SetSniffTimeout 设置进程级嗅探超时；d <= 0 用默认值。
func SetSniffTimeout(d time.Duration) {
	if d <= 0 {
		d = DefaultSniffTimeout
	}
	sniffTimeout.Store(int64(d))
}

// SniffTimeout 返回当前生效的嗅探超时。
func SniffTimeout() time.Duration { return time.Duration(sniffTimeout.Load()) }

type sniffConn struct {
	plane *routedDataPlane
	rt    *Runtime
	meta  route.Meta
	dest  M.Socksaddr
	// ctx 与入站的 ctx 脱开取消，Close 时取消，正在进行的拨号随之中止。
	ctx    context.Context
	cancel context.CancelFunc
	// release 还连接数名额（批 2a，可为 nil，可重复调）：上游建成后随租约还，没建成时在这里还。
	release func()
	ready   chan struct{} // 拨号有了结果（成功、失败或已关闭）时关闭

	mu      sync.Mutex
	buf     []byte
	up      net.Conn
	err     error
	settled bool // 已有结果（up 或 err 之一已定）
	closed  bool
	timer   *time.Timer
	// 拨号前设的截止时间，拨号成功后补到上游。
	rd, wd time.Time
}

func newSniffConn(ctx context.Context, plane *routedDataPlane, rt *Runtime, meta route.Meta, dest M.Socksaddr, release func()) *sniffConn {
	c := &sniffConn{plane: plane, rt: rt, meta: meta, dest: dest, ready: make(chan struct{})}
	c.ctx, c.cancel = context.WithCancel(context.WithoutCancel(ctx))
	c.release = release
	c.mu.Lock()
	c.timer = time.AfterFunc(SniffTimeout(), c.onTimeout)
	c.mu.Unlock()
	return c
}

// onTimeout：客户端在超时内没发够数据，按已攒的字节能认出多少算多少，拨号。
func (c *sniffConn) onTimeout() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.settled {
		r, _ := sniff.Sniff(c.buf)
		c.dialLocked(r)
	}
}

// dialLocked 按嗅探结果选出站、拨号并写出攒下的字节。调用方持有 mu；拨号期间 Close
// 先取消 ctx（不拿锁），拨号随之返回。
func (c *sniffConn) dialLocked(r sniff.Result) {
	c.timer.Stop()
	meta := c.meta
	meta.AppProtocol = r.Protocol
	if meta.Domain == "" {
		meta.Domain = r.Domain
	}
	ctx, cancel := context.WithTimeout(c.ctx, sniffDialTimeout)
	up, err := c.rt.DialTCP(ctx, meta, c.dest)
	cancel()
	c.plane.recordAccess(c.rt, meta, c.dest, err != nil)
	if err == nil && len(c.buf) > 0 {
		if _, err = up.Write(c.buf); err != nil {
			_ = up.Close()
		}
	}
	c.buf = nil
	if err == nil && c.closed {
		_ = up.Close()
		err = net.ErrClosed
	}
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

func (c *sniffConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	if c.settled {
		up, err := c.up, c.err
		c.mu.Unlock()
		if err != nil {
			return 0, err
		}
		return up.Write(p)
	}
	defer c.mu.Unlock()
	c.buf = append(c.buf, p...)
	r, done := sniff.Sniff(c.buf)
	if !done && len(c.buf) < sniff.MaxBytes {
		return len(p), nil
	}
	c.dialLocked(r)
	if c.err != nil {
		return 0, c.err
	}
	return len(p), nil
}

// Read 等拨号有结果再读上游。拨号前等待的上限是嗅探超时加拨号超时，Close 立即打断。
func (c *sniffConn) Read(p []byte) (int, error) {
	select {
	case <-c.ready:
	case <-c.ctx.Done():
		return 0, net.ErrClosed
	}
	c.mu.Lock()
	up, err := c.up, c.err
	c.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return up.Read(p)
}

// CloseWrite：客户端说完了（如发完 HTTP 请求后半关闭），没认全也立即拨号，再把半关闭传给上游。
func (c *sniffConn) CloseWrite() error {
	c.mu.Lock()
	if !c.settled {
		r, _ := sniff.Sniff(c.buf)
		c.dialLocked(r)
	}
	up, err := c.up, c.err
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if cw, ok := up.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (c *sniffConn) Close() error {
	c.cancel()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.buf = nil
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

func (c *sniffConn) upstream() net.Conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.up
}

func (c *sniffConn) LocalAddr() net.Addr {
	if up := c.upstream(); up != nil {
		return up.LocalAddr()
	}
	return &net.TCPAddr{}
}

func (c *sniffConn) RemoteAddr() net.Addr {
	if up := c.upstream(); up != nil {
		return up.RemoteAddr()
	}
	return c.dest.TCPAddr()
}

func (c *sniffConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

func (c *sniffConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	up := c.up
	if up == nil {
		c.rd = t
	}
	c.mu.Unlock()
	if up != nil {
		return up.SetReadDeadline(t)
	}
	return nil
}

func (c *sniffConn) SetWriteDeadline(t time.Time) error {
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

// DirectRead / DirectWrite 实现 core.DirectStream：拨号成功后攒的字节已经写出、没有残留，
// 交出上游，转发中途就能切回 splice。拨号前返回 nil。
func (c *sniffConn) DirectRead() net.Conn  { return c.upstream() }
func (c *sniffConn) DirectWrite() net.Conn { return c.upstream() }

// giveBack 在上游没建成时还连接数名额。
func (c *sniffConn) giveBack() {
	if c.release != nil {
		c.release()
	}
}

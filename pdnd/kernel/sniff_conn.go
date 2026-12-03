package kernel

import (
	"context"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/route"
	"github.com/aegispanel/nodeagent/sniff"
	M "github.com/sagernet/sing/common/metadata"
)

// 按需嗅探（TCP；UDP 的 QUIC 嗅探见 sniff_packet.go）。
//
// 目标没有域名、而分流规则用得上域名或应用层协议时（route.Engine.NeedsSniff），数据面不立即拨号，
// 而是交给入站一个 sniffConn：客户端最先写来的字节先攒着，认出 TLS SNI / HTTP Host / BitTorrent 后
// 按嗅探结果补全 meta（应用层协议；目标没有域名时补上嗅出的域名）选出站、拨号，再把攒的字节原样写出去。
// 拨的仍是客户端给的目标地址：嗅探结果只用于选出站与访问留证。
//
// 服务端先说话的协议（SMTP、SSH 等）客户端不先发数据：等满嗅探超时就按原信息拨号。
// 代价：拨号推迟到首批数据之后，拨号失败不能再在入站握手阶段回给客户端（SOCKS 回不了失败码），
// 表现为连接建立后立即断开。只有规则用得上时才走这里。

// DefaultSniffTimeout 是等客户端首批数据的默认上限（config.json 的 runtime.sniff_timeout_ms）。
const DefaultSniffTimeout = 300 * time.Millisecond

// sniffDialTimeout 是嗅探之后建上游的上限：建上游用的 ctx 与入站的 ctx 脱开取消
// （入站的 ctx 可能在 DialTCP 返回后就结束），超时在这里补上。
const sniffDialTimeout = 15 * time.Second

var sniffTimeout atomic.Int64

func init() { sniffTimeout.Store(int64(DefaultSniffTimeout)) }

// SetSniffTimeout 设置进程级的嗅探等待上限；d <= 0 用默认值。只影响之后新建的连接。
func SetSniffTimeout(d time.Duration) {
	if d <= 0 {
		d = DefaultSniffTimeout
	}
	sniffTimeout.Store(int64(d))
}

// sniffedMeta 把嗅探结果补进 meta：应用层协议照填；客户端给的目标已有域名时以它为准。
func sniffedMeta(meta route.Meta, r sniff.Result) route.Meta {
	meta.AppProtocol = r.Protocol
	if meta.Domain == "" {
		meta.Domain = r.Domain
	}
	return meta
}

// 嗅探包装的状态只往前走：攒数据 → 建上游（先下结论的一方去建：写入方或超时计时器）→ 有结果。
const (
	sniffPending = iota
	sniffDialing
	sniffSettled
)

// sniffUpstream 是 net.Conn 与 net.PacketConn 共有、嗅探包装要转交的部分。
type sniffUpstream interface {
	Close() error
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

// sniffGate 是 TCP、UDP 两种嗅探包装共用的部分：上游定下来之前记下截止时间、让读写等结果，
// 定下来之后把截止时间补到上游、读写直接交给上游。
type sniffGate[U sniffUpstream] struct {
	// ctx 与入站的 ctx 脱开取消，Close 时取消，正在建的上游随之中止。
	ctx    context.Context
	cancel context.CancelFunc
	ready  chan struct{} // 有结果时关闭（建成、失败或已关闭）

	mu     sync.Mutex
	state  int
	closed bool
	// up 在建好、写首批数据之前就挂上（attach，flushing 为真），Close 与截止时间从那时起直接作用在它上面：
	// 上游不读时首批写会挂住，不能等写完才让收尾够得着。有结果且 err 为 nil 时可用；ready 关闭后不再变。
	up       U
	flushing bool
	err      error
	timer    *time.Timer
	rd, wd   time.Time // 上游定下来之前设的截止时间
	// kick 在截止时间变化时关闭再换新，叫醒等结果的读写重新看截止时间。
	kick chan struct{}
	// release 归还数据面在嗅探之前占的连接数名额（conn_quota.go；可为 nil，可重复调用）。Close 时调：没建成上游就
	// 关掉的靠它还，建成的由上游租约的关闭钩子先还了，这里再调不重复。构造后、交出包装之前设好。
	release func()
}

// start 起嗅探超时计时器；onTimeout 在计时器的 goroutine 里跑。
func (g *sniffGate[U]) start(ctx context.Context, onTimeout func()) {
	g.ctx, g.cancel = context.WithCancel(context.WithoutCancel(ctx))
	g.ready = make(chan struct{})
	g.kick = make(chan struct{})
	g.mu.Lock()
	g.timer = time.AfterFunc(time.Duration(sniffTimeout.Load()), onTimeout)
	g.mu.Unlock()
}

// claim 由下结论的一方在持有 mu 时调：还在攒数据就转为建上游并返回真，否则返回假（已经有人在建或已关闭）。
func (g *sniffGate[U]) claim() bool {
	if g.state != sniffPending {
		return false
	}
	g.state = sniffDialing
	g.timer.Stop()
	return true
}

// attach 在上游建好、写首批数据之前调：之前设的截止时间补到上游，之后的 Close 与截止时间直接作用在它上面。
// 建上游期间已经 Close 的，当场关掉上游并返回 net.ErrClosed。
func (g *sniffGate[U]) attach(up U) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		_ = up.Close()
		return net.ErrClosed
	}
	if !g.rd.IsZero() {
		_ = up.SetReadDeadline(g.rd)
	}
	if !g.wd.IsZero() {
		_ = up.SetWriteDeadline(g.wd)
	}
	g.up, g.flushing = up, true
	return nil
}

// settle 记下建上游的结果并返回最终的错误。
func (g *sniffGate[U]) settle(up U, err error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.settleLocked(up, err)
}

// settleLocked 同 settle，调用方持有 mu。up 必须已经 attach 过（err 为 nil 时）；写首批期间已经 Close 的，
// 上游已由 close 关掉，结果记为 net.ErrClosed。
func (g *sniffGate[U]) settleLocked(up U, err error) error {
	var zero U
	if err == nil && g.closed {
		_ = up.Close()
		err = net.ErrClosed
	}
	if err == nil {
		g.up = up
	} else {
		g.up = zero
		g.err = base.MarkConnError(base.ConnErrUpstream, err)
	}
	g.flushing = false
	g.state = sniffSettled
	close(g.ready)
	return g.err
}

// await 等上游定下来。对应方向的截止时间到了返回超时（转发收尾靠设截止时间打断读写），Close 立即打断。
func (g *sniffGate[U]) await(write bool) (U, error) {
	var zero U
	for {
		g.mu.Lock()
		if g.state == sniffSettled {
			up, err := g.up, g.err
			g.mu.Unlock()
			return up, err
		}
		deadline, kick := g.rd, g.kick
		if write {
			deadline = g.wd
		}
		g.mu.Unlock()
		var expire <-chan time.Time
		var timer *time.Timer
		if !deadline.IsZero() {
			d := time.Until(deadline)
			if d <= 0 {
				return zero, os.ErrDeadlineExceeded
			}
			timer = time.NewTimer(d)
			expire = timer.C
		}
		select {
		case <-g.ready:
		case <-kick:
		case <-g.ctx.Done():
			return zero, net.ErrClosed
		case <-expire:
			return zero, os.ErrDeadlineExceeded
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// settled 返回已建好的上游；还没定下来或失败时 ok 为假。
func (g *sniffGate[U]) settled() (U, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.up, g.state == sniffSettled && g.err == nil
}

// close 关闭包装：还在攒数据就直接以「已关闭」定下结果（drop 在持有 mu 时丢掉攒的数据）；正在建上游的，
// 取消 ctx 让它中止，建好的由 attach 关；正在写首批或已建好的关上游（打断挂着的首批写）。
func (g *sniffGate[U]) close(drop func()) error {
	g.cancel()
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	up, live := g.up, g.flushing || (g.state == sniffSettled && g.err == nil)
	if g.state == sniffPending {
		g.timer.Stop()
		drop()
		g.err = net.ErrClosed
		g.state = sniffSettled
		close(g.ready)
	}
	g.mu.Unlock()
	var err error
	if live {
		err = up.Close()
	}
	if g.release != nil {
		g.release()
	}
	return err
}

func (g *sniffGate[U]) SetDeadline(t time.Time) error {
	if err := g.SetReadDeadline(t); err != nil {
		return err
	}
	return g.SetWriteDeadline(t)
}

func (g *sniffGate[U]) SetReadDeadline(t time.Time) error { return g.setDeadline(t, false) }

func (g *sniffGate[U]) SetWriteDeadline(t time.Time) error { return g.setDeadline(t, true) }

func (g *sniffGate[U]) setDeadline(t time.Time, write bool) error {
	g.mu.Lock()
	if g.state == sniffSettled {
		up, err := g.up, g.err
		g.mu.Unlock()
		switch {
		case err != nil:
			return nil
		case write:
			return up.SetWriteDeadline(t)
		default:
			return up.SetReadDeadline(t)
		}
	}
	if write {
		g.wd = t
	} else {
		g.rd = t
	}
	if g.flushing { // 正在写首批：截止时间也要打断这次写
		if write {
			_ = g.up.SetWriteDeadline(t)
		} else {
			_ = g.up.SetReadDeadline(t)
		}
	}
	close(g.kick)
	g.kick = make(chan struct{})
	g.mu.Unlock()
	return nil
}

// sniffConn 是 TCP 的嗅探包装，见文件头。
type sniffConn struct {
	sniffGate[net.Conn]
	meta route.Meta
	dest M.Socksaddr
	// dial 按补全后的 meta 选出站、拨 dest（数据面传进来，访问留证也在里面记）。
	dial func(context.Context, route.Meta) (net.Conn, error)
	// buf 是攒下的客户端字节（全部，按序转交上游）；sniffer 只解析其中前 sniff.MaxBytes，增量地解（不每次重解）。都由 mu 保护。
	buf     []byte
	sniffer sniff.StreamSniffer
}

var _ net.Conn = (*sniffConn)(nil)

func newSniffConn(ctx context.Context, meta route.Meta, dest M.Socksaddr, dial func(context.Context, route.Meta) (net.Conn, error)) *sniffConn {
	c := &sniffConn{meta: meta, dest: dest, dial: dial}
	c.start(ctx, c.onTimeout)
	return c
}

// onTimeout：客户端在超时内没发够数据，按已攒的字节能认出多少算多少，建上游。
func (c *sniffConn) onTimeout() {
	if buf, r, ok := c.claimBuf(); ok {
		_ = c.connect(r, buf)
	}
}

// claimBuf 转为建上游，取走攒的字节与目前认出的结果；已经有人在建或已关闭时 ok 为假。
func (c *sniffConn) claimBuf() ([]byte, sniff.Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.claim() {
		return nil, sniff.Result{}, false
	}
	buf := c.buf
	c.buf = nil
	return buf, c.sniffer.Result(), true
}

// connect 按嗅探结果拨号，写出攒的字节，记下结果。
func (c *sniffConn) connect(r sniff.Result, buf []byte) error {
	ctx, cancel := context.WithTimeout(c.ctx, sniffDialTimeout)
	up, err := c.dial(ctx, sniffedMeta(c.meta, r))
	cancel()
	if err == nil {
		// 先挂上再写：上游不读时这次写会挂住，要靠截止时间与 Close 打断
		if err = c.attach(up); err == nil && len(buf) > 0 {
			if _, err = up.Write(buf); err != nil {
				_ = up.Close()
			}
		}
	}
	return c.settle(up, err)
}

func (c *sniffConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	if c.state == sniffPending {
		// 全部字节都攒着按序转交，嗅探只看前 sniff.MaxBytes（StreamSniffer 自己截断，攒满即下结论）
		c.buf = append(c.buf, p...)
		r, done := c.sniffer.Add(p)
		if !done {
			c.mu.Unlock()
			return len(p), nil
		}
		c.claim()
		buf := c.buf
		c.buf = nil
		c.mu.Unlock()
		if err := c.connect(r, buf); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	c.mu.Unlock()
	up, err := c.await(true)
	if err != nil {
		return 0, err
	}
	return up.Write(p)
}

// Read 等上游定下来再读：之前的上限是嗅探超时加建上游的超时，截止时间与 Close 立即打断。
func (c *sniffConn) Read(p []byte) (int, error) {
	up, err := c.await(false)
	if err != nil {
		return 0, err
	}
	return up.Read(p)
}

// CloseWrite：客户端说完了（如发完请求后半关闭），没认全也立即建上游，再把半关闭传给上游。
func (c *sniffConn) CloseWrite() error {
	if buf, r, ok := c.claimBuf(); ok {
		if err := c.connect(r, buf); err != nil {
			return err
		}
	}
	up, err := c.await(true)
	if err != nil {
		return err
	}
	if cw, ok := up.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (c *sniffConn) Close() error { return c.close(func() { c.buf = nil }) }

func (c *sniffConn) LocalAddr() net.Addr {
	if up, ok := c.settled(); ok {
		return up.LocalAddr()
	}
	// 上游还没定：给一个合法的未指定地址（0.0.0.0:0）。空 IP 的 TCPAddr 会让拿它填应答的调用方出错：mieru 写 SOCKS5
	// 应答的绑定地址时报 unrecognized address type、断开连接，分流里有应用层协议条件时 mieru TCP 全连不上。
	return &net.TCPAddr{IP: net.IPv4zero}
}

func (c *sniffConn) RemoteAddr() net.Addr {
	if up, ok := c.settled(); ok {
		return up.RemoteAddr()
	}
	return c.dest.TCPAddr()
}

// DirectRead / DirectWrite 实现 core.DirectStream：上游建好后攒的字节已经写出、包装里没有残留，
// 交出上游，转发中途就能切回 splice。之前返回 nil。
func (c *sniffConn) DirectRead() net.Conn  { return c.direct() }
func (c *sniffConn) DirectWrite() net.Conn { return c.direct() }

func (c *sniffConn) direct() net.Conn {
	if up, ok := c.settled(); ok {
		return up
	}
	return nil
}

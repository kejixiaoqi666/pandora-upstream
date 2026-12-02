//go:build linux

package udpbatch

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/pion/transport/v5"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// 给 ICE（Fraw 的 WebRTC 传输）用的批量收发 UDP socket。
//
// pion 每个 UDP 报文一次 recvfrom/sendto，实测在 1 核测试机上 sendto 占两端 CPU 的 26%～31%，
// 成了 Fraw UDP 的主要上限。这里在 socket 外包一层：
//   - 发：WriteTo 只把报文拷进队列就返回，由一个发送协程用 sendmmsg 一次发出队列里的全部（至多 batchMax 个）。
//     发送空闲时队列里只有一个报文，一条一发，不加延迟；发送忙时后到的自然合批。
//   - 收：recvmmsg 一次收多个，逐个交给 ICE。批大小从 1 起步，收满就翻倍、连续只收到 1 个就缩回，
//     空闲的 socket 不占多余缓冲。
//
// 线上字节不变。只包 udp4/udp6，且不内嵌 *net.UDPConn：未批量的收发方法不透出，ICE 也就不会绕过去。

const (
	batchMax      = 32   // 单次收发的报文数上限
	batchQueueMax = 256  // 发送队列上限，满了 WriteTo 阻塞（和 socket 发送缓冲满时一样）
	batchPktSize  = 4096 // 单个收包缓冲，大于 WebRTC 的 MTU（1200～1500）
	batchShrinkAt = 64   // 连续这么多次只收到 1 个就缩回批大小 1

	closeDrainWait = 200 * time.Millisecond // Close 等发送协程发完剩余报文的上限
)

type batchIO interface {
	ReadBatch([]ipv4.Message, int) (int, error)
	WriteBatch([]ipv4.Message, int) (int, error)
}

// batchEnabled 为 false 时一律不包装（运维开关，也用于同机对照）。
var batchEnabled = os.Getenv("PDND_UDP_BATCH") != "0"

var pktPool = sync.Pool{New: func() any { b := make([]byte, batchPktSize); return &b }}

type outPkt struct {
	buf  *[]byte
	n    int
	addr *net.UDPAddr
}

type batchConn struct {
	udp *net.UDPConn
	io  batchIO

	// 收：只有 ICE 的读协程会调，不需要锁。
	rmsgs  []ipv4.Message
	rbufs  []*[]byte
	rhead  int // 已收到、尚未交给调用方的区间 [rhead, rcount)
	rcount int
	rsolo  int // 连续只收到 1 个的次数

	noBatchRead  bool // recvmmsg 不可用，已退回逐包
	noBatchWrite bool // sendmmsg 不可用，已退回逐包
	noGSO        bool // 路径不支持 UDP_SEGMENT，已退回只用 sendmmsg（只有发送协程读写）

	// 发
	mu       sync.Mutex
	notEmpty *sync.Cond
	notFull  *sync.Cond
	queue    []outPkt
	closed   bool
	drained  chan struct{} // 发送协程退出（队列里剩下的报文已尽力发完）后关闭
	lastAP   netip.AddrPort
	lastAddr *net.UDPAddr
}

// Wrap 在 udp4/udp6 的 *net.UDPConn 外包批量层；其它情况原样返回。
func Wrap(network string, pc net.PacketConn) net.PacketConn {
	udp, ok := pc.(*net.UDPConn)
	if !ok || !batchEnabled {
		return pc
	}
	c := &batchConn{udp: udp}
	switch socketFamily(network, udp) {
	case 4:
		c.io = ipv4.NewPacketConn(udp)
	case 6:
		c.io = ipv6.NewPacketConn(udp)
	default:
		return pc
	}
	c.notEmpty = sync.NewCond(&c.mu)
	c.notFull = sync.NewCond(&c.mu)
	c.drained = make(chan struct{})
	c.growRead(1)
	go c.writeLoop()
	return c
}

// socketFamily 返回 socket 的地址族（4 或 6），认不出（如双栈通配）返回 0。
// ICE 的主机候选传的 network 是「udp」，要看绑定的本地地址：具体 IPv4 地址对应 AF_INET。
func socketFamily(network string, udp *net.UDPConn) int {
	switch network {
	case "udp4":
		return 4
	case "udp6":
		return 6
	}
	local, ok := udp.LocalAddr().(*net.UDPAddr)
	if !ok || local.IP == nil || local.IP.IsUnspecified() {
		return 0
	}
	if local.IP.To4() != nil {
		return 4
	}
	return 6
}

func (c *batchConn) growRead(size int) {
	for len(c.rbufs) < size {
		b := pktPool.Get().(*[]byte)
		c.rbufs = append(c.rbufs, b)
		c.rmsgs = append(c.rmsgs, ipv4.Message{Buffers: [][]byte{*b}})
	}
}

func (c *batchConn) shrinkRead() {
	for len(c.rbufs) > 1 {
		last := len(c.rbufs) - 1
		pktPool.Put(c.rbufs[last])
		c.rbufs[last] = nil
		c.rbufs, c.rmsgs = c.rbufs[:last], c.rmsgs[:last]
	}
}

// fill 阻塞到至少收到一个报文。
func (c *batchConn) fill() error {
	for {
		for i := range c.rmsgs {
			c.rmsgs[i].Buffers[0] = (*c.rbufs[i])[:batchPktSize]
		}
		n, err := c.readBatch()
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		c.rhead, c.rcount = 0, n
		switch {
		case n == len(c.rmsgs) && n < batchMax:
			c.rsolo = 0
			c.growRead(min(n*2, batchMax))
		case n == 1:
			c.rsolo++
			if c.rsolo >= batchShrinkAt && len(c.rmsgs) > 1 {
				c.rsolo = 0
				c.shrinkRead()
			}
		default:
			c.rsolo = 0
		}
		return nil
	}
}

// readBatch 优先 recvmmsg；系统调用被拒（ENOSYS/EPERM/EINVAL，如被沙箱过滤）就永久退回逐包 recvmsg。
func (c *batchConn) readBatch() (int, error) {
	if !c.noBatchRead {
		n, err := c.io.ReadBatch(c.rmsgs, 0)
		if err == nil || !syscallRefused(err) {
			return n, err
		}
		c.noBatchRead = true
	}
	m := &c.rmsgs[0]
	n, _, flags, addr, err := c.udp.ReadMsgUDP(m.Buffers[0], nil)
	if err != nil {
		return 0, err
	}
	m.N, m.Flags, m.Addr = n, flags, addr
	return 1, nil
}

func syscallRefused(err error) bool {
	return errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EINVAL)
}

func (c *batchConn) next(b []byte) (int, net.Addr, error) {
	for {
		if c.rhead >= c.rcount {
			if err := c.fill(); err != nil {
				return 0, nil, err
			}
		}
		m := &c.rmsgs[c.rhead]
		c.rhead++
		if m.Flags&0x20 != 0 { // MSG_TRUNC：缓冲装不下，丢掉
			continue
		}
		return copy(b, m.Buffers[0][:m.N]), m.Addr, nil
	}
}

func (c *batchConn) ReadFrom(b []byte) (int, net.Addr, error) { return c.next(b) }

func (c *batchConn) ReadFromAddrPort(b []byte) (int, netip.AddrPort, error) {
	n, addr, err := c.next(b)
	if err != nil {
		return 0, netip.AddrPort{}, err
	}
	if u, ok := addr.(*net.UDPAddr); ok {
		return n, u.AddrPort(), nil
	}
	return n, netip.AddrPort{}, nil
}

func (c *batchConn) enqueue(b []byte, addr *net.UDPAddr) (int, error) {
	if len(b) > batchPktSize {
		return 0, net.ErrClosed // 超过缓冲的报文 ICE 不会发（MTU 1200），当作不可发
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.queue) >= batchQueueMax && !c.closed {
		c.notFull.Wait()
	}
	if c.closed {
		return 0, net.ErrClosed
	}
	p := pktPool.Get().(*[]byte)
	n := copy(*p, b)
	c.queue = append(c.queue, outPkt{buf: p, n: n, addr: addr})
	c.notEmpty.Signal()
	return len(b), nil
}

func (c *batchConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	u, ok := addr.(*net.UDPAddr)
	if !ok {
		return 0, &net.OpError{Op: "write", Net: "udp", Addr: addr, Err: net.ErrClosed}
	}
	return c.enqueue(b, u)
}

func (c *batchConn) WriteToAddrPort(b []byte, ap netip.AddrPort) (int, error) {
	c.mu.Lock()
	if c.lastAddr == nil || c.lastAP != ap {
		c.lastAP, c.lastAddr = ap, net.UDPAddrFromAddrPort(ap)
	}
	addr := c.lastAddr
	c.mu.Unlock()
	return c.enqueue(b, addr)
}

func (c *batchConn) writeLoop() {
	defer close(c.drained)
	st := newSendState()
	batch := make([]outPkt, 0, batchMax)
	var lastFlush time.Time
	for {
		c.mu.Lock()
		for len(c.queue) == 0 && !c.closed {
			c.notEmpty.Wait()
		}
		// 关闭时队列里还有的报文（SCTP 的 SHUTDOWN / ABORT 这类收尾包）先发完再退出，
		// 不能丢：对端靠它们才知道会话结束；Close 会等这里退出（有时限）再关 socket。
		if c.closed && len(c.queue) == 0 {
			c.mu.Unlock()
			return
		}
		if !c.closed && microBatch.Load() && len(c.queue) < microWant && time.Since(lastFlush) < microBusy {
			// 刚发过、队里又只有零星几个：多半是大流量下生产者逐包入队，让出一下，凑够一批再发。
			c.mu.Unlock()
			for i := 0; i < 2; i++ {
				runtime.Gosched()
			}
			c.mu.Lock()
			if len(c.queue) < microWant && !c.closed {
				c.mu.Unlock()
				time.Sleep(microSleep)
				c.mu.Lock()
			}
			if c.closed || len(c.queue) == 0 {
				c.mu.Unlock()
				continue
			}
		}
		k := min(len(c.queue), batchMax)
		batch = append(batch[:0], c.queue[:k]...)
		c.queue = append(c.queue[:0], c.queue[k:]...)
		c.notFull.Broadcast()
		c.mu.Unlock()

		c.flush(st, batch)
		lastFlush = time.Now()
		for _, p := range batch {
			pktPool.Put(p.buf)
		}
	}
}

// flush 发出 batch 里的全部报文：能合的合成 GSO 消息，再用 sendmmsg 一次发出。
func (c *batchConn) flush(st *sendState, batch []outPkt) {
	for pos := 0; pos < len(batch); {
		st.build(batch[pos:], gsoEnabled && !c.noGSO && !c.noBatchWrite)
		restart := false
		for sent := 0; sent < len(st.msgs) && !restart; {
			if c.noBatchWrite {
				// sendmmsg 不可用：逐包 sendto（此时不会有 GSO 消息，build 已按逐包构造）。
				_, _ = c.udp.WriteToUDP(st.msgs[sent].Buffers[0], st.msgs[sent].Addr.(*net.UDPAddr))
				pos += st.counts[sent]
				sent++
				continue
			}
			n, err := c.io.WriteBatch(st.msgs[sent:], 0)
			if err != nil && n <= 0 {
				switch {
				case len(st.msgs[sent].OOB) > 0 && gsoUnsupported(err):
					c.noGSO = true // 这条路径不支持 GSO：本批剩余部分起改用普通 sendmmsg
					restart = true
				case syscallRefused(err):
					c.noBatchWrite = true // sendmmsg 被拒：本条起改逐包
					restart = true
				case c.isClosed():
					return
				default:
					// 单个目的地址出错（不可达等）只丢这一条，其余继续。
					pos += st.counts[sent]
					sent++
				}
				continue
			}
			if err != nil && c.isClosed() {
				return
			}
			for i := 0; i < n; i++ {
				if len(st.msgs[sent+i].OOB) > 0 {
					gsoSent.Add(uint64(st.counts[sent+i]))
				}
				pos += st.counts[sent+i]
			}
			sent += n
		}
	}
}

func (c *batchConn) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *batchConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.notEmpty.Broadcast()
	c.notFull.Broadcast()
	c.mu.Unlock()
	// 等发送协程把队列里剩下的报文发完；发送卡住（socket 缓冲满）最多等 closeDrainWait。
	select {
	case <-c.drained:
	case <-time.After(closeDrainWait):
	}
	return c.udp.Close()
}

func (c *batchConn) LocalAddr() net.Addr { return c.udp.LocalAddr() }

// 写期限不转给底层 socket：WriteTo 只是入队，真正的 sendmmsg 在内部发送协程里。ICE / DTLS 收尾时会把
// 写期限设成「现在」去打断阻塞的写，转下去就让队里还没发的收尾包（SCTP 的 SHUTDOWN / ABORT）全部 i/o timeout 丢掉，
// 对端只能等自己超时（微合批把包在队里多留几十微秒后，这个窗口才被稳定撞上）。
func (c *batchConn) SetDeadline(t time.Time) error     { return c.udp.SetReadDeadline(t) }
func (c *batchConn) SetReadDeadline(t time.Time) error { return c.udp.SetReadDeadline(t) }
func (c *batchConn) SetWriteDeadline(time.Time) error  { return nil }

// 以下补齐 pion 的 transport.UDPConn（ICE 的主机候选经 ListenUDP 拿到的是它）。
// 批量层只收发无连接的报文：Write（要求已 connect）与带控制信息的收发不支持，
// ICE 的主机候选不使用这些。

func (c *batchConn) RemoteAddr() net.Addr                             { return nil }
func (c *batchConn) SetReadBuffer(n int) error                        { return c.udp.SetReadBuffer(n) }
func (c *batchConn) SetWriteBuffer(n int) error                       { return c.udp.SetWriteBuffer(n) }
func (c *batchConn) Read(b []byte) (int, error)                       { n, _, err := c.next(b); return n, err }
func (c *batchConn) Write([]byte) (int, error)                        { return 0, errUnconnected }
func (c *batchConn) WriteToUDP(b []byte, a *net.UDPAddr) (int, error) { return c.enqueue(b, a) }

func (c *batchConn) ReadFromUDP(b []byte) (int, *net.UDPAddr, error) {
	n, addr, err := c.next(b)
	u, _ := addr.(*net.UDPAddr)
	return n, u, err
}

func (c *batchConn) ReadMsgUDP(b, _ []byte) (int, int, int, *net.UDPAddr, error) {
	n, u, err := c.ReadFromUDP(b)
	return n, 0, 0, u, err
}

func (c *batchConn) WriteMsgUDP(b, oob []byte, a *net.UDPAddr) (int, int, error) {
	if len(oob) != 0 {
		return 0, 0, errUnconnected
	}
	n, err := c.enqueue(b, a)
	return n, 0, err
}

var errUnconnected = errors.New("批量 UDP 层不支持已连接写与控制信息")

var _ transport.UDPConn = (*batchConn)(nil)

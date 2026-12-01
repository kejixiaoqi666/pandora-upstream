package kernel

import (
	"container/list"
	"errors"
	"net"
	"os"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// 节点总带宽上限。
//
// 面板配置文档顶层 bandwidth_limit_mbps（Mbps，1 到 nodeBandwidthMaxMbps，没给 = 不限）是这个入站
// 全部用户合计的速度上限，上下行合计。与按用户限速（core/ratelimit.go、节点级 speed_limit_kbps）各管各的、
// 叠加生效：用户桶管「一个人最多多快」，这个桶管「整个入站最多多快」。
//
// 为什么挂在统一出口、包上游连接：总量不需要知道是哪个用户，routedDataPlane 拨出的上游 TCP 连接与
// UDP 会话套一层共用的令牌桶，所有协议一处改完。代价是套了的连接不再 splice（core.tcpConnOf 认不出包装，
// 包装也故意不实现 TransparentConn，否则 splice 会绕过限速），UDP 上游的批量收发同样退回逐包，
// 只在配了上限的入站上发生；没配时 limitTCP / limitUDP 原样返回，零开销。
//
// 桶的规矩（TCP 与 UDP 不对称，是故意的）：
//   - UDP 从不等：SS 的 UDP 上行在全入站共用的读循环里同步写，等令牌会卡住所有人的 UDP。令牌够就扣，
//     不够时允许欠到 debt，再欠就丢包（与链路拥塞丢包同语义，QUIC 等自带拥塞控制的会退让）。
//     丢掉的上行包 WriteTo 返回 0（与按用户限速丢包同一个口径），调用方按返回值记流量，丢的不计费。
//   - TCP 按到达顺序排队（queue）：只有队首在等余额，余额 ≥ 0 就整块扣下 step 以内（可以扣成负数）、出队、
//     把下一个叫成队首；其余的等「轮到自己」，不睡定时器。所以 TCP 最多让余额欠一个 step，与连接数无关；
//     先来先得，一次取得多的不会被取得少的挤掉，最长等待是队里各块之和除以速率。队列空且余额 ≥ 0 时直接取。
//     排队可被连接关闭、读写截止时间、入站关闭打断，被打断的出队；取额度之前先看这三样，已终止就不取。
//     写：先取后写，被打断时这一段既没写出去也没扣。
//     读：先从底层读（最多一个 step：数据已在内核缓冲里，拖着不读只会让对端重传），再取；被打断时这次 Read
//     返回 0 与错误，读到的数据留在连接里（held），下次 Read 先取额度再按顺序交出，不丢不重复。连接关掉、
//     入站关闭时留下的数据直接丢：没扣过额度，也没交给调用方，不计费。并发的 Read 由 readMu 串行。
//   - 不用 x/time/rate：它的预约把 TCP 排到未来，UDP 要么跟着排（16 条 TCP 排队时 UDP 包几乎全丢），
//     要么不排却仍按原定时间放行已排好的 TCP（超出上界）。
//   - 有 TCP 在等时 UDP 最多拿一半：另记一个按 rate/2 回填的 UDP 份额，份额用完且有 TCP 在等就丢 UDP 包。
//     否则一个用户灌 UDP 就能把全入站的 TCP 饿死（实测 TCP 掉到 0）。没有 TCP 在等时不看份额，UDP 可以用满。
//     份额上下行共用：同一个用户把上行灌满时，回包也被份额挡掉大半（实测下行只剩约 0.01 Mbps）。
//   - 容量按速率缩放：burst 取 burstWindow 的量（至少 nodeBandwidthMinBurst），低速率下交互延迟不被大突发拖慢。
//
// 任意一段时间 T 内放出的字节不超过 rate·T + burst + max(step, debt + 一个最大 UDP 包)。

const (
	// nodeBandwidthMaxMbps 是总带宽上限的最大取值（100 Gbps），与面板 protocol.BandwidthLimitMax 同值。
	nodeBandwidthMaxMbps = 100_000
	// burstWindow：桶容量是这么长时间的量。
	burstWindow = 50 * time.Millisecond
	// nodeBandwidthMinBurst 是桶容量下限，低速率下也装得下几次 TCP 小块读写。
	nodeBandwidthMinBurst = 16 << 10
	// nodeBandwidthMaxStep 是 TCP 一次取令牌的上限：高速率下 burst/4 很大，取太大一块会让别的连接干等。
	nodeBandwidthMaxStep = 256 << 10
)

// nodeBandwidthMbps 取面板配置文档里的 bandwidth_limit_mbps；没给、不是 1 到上限的整数都当不限（0）。
func nodeBandwidthMbps(cfg *core.InboundConfig) int {
	if cfg == nil {
		return 0
	}
	return envelopeLimit(cfg.Raw["bandwidth_limit_mbps"], nodeBandwidthMaxMbps)
}

// nodeBandwidth 是一个入站全部上游连接共用的令牌桶（字节）。
type nodeBandwidth struct {
	rate  float64 // 每秒字节
	burst float64 // 余额上限
	debt  float64 // UDP 最多欠多少
	step  int     // TCP 一次最多取多少（也最多欠这么多）

	done      chan struct{} // 入站关闭时关上，叫醒所有在等令牌的 TCP 读写
	closeOnce sync.Once

	mu     sync.Mutex
	tokens float64
	// queue 是按到达顺序排队等额度的 TCP 读写（*bwTicket）；不空时 UDP 受 udpTokens 约束。
	queue list.List
	// udpTokens 是 UDP 的份额：按 rate/2 回填，夹在 ±burst/2 之间（下限让份额用超后很快恢复）。
	udpTokens float64
	last      time.Time
}

// newNodeBandwidth 按入站配置建总带宽令牌桶；不限时返回 nil。
func newNodeBandwidth(cfg *core.InboundConfig) *nodeBandwidth {
	mbps := nodeBandwidthMbps(cfg)
	if mbps <= 0 {
		return nil
	}
	perSecond := float64(mbps) * 1_000_000 / 8
	burst := max(perSecond*burstWindow.Seconds(), nodeBandwidthMinBurst)
	return &nodeBandwidth{
		rate:      perSecond,
		burst:     burst,
		debt:      burst,
		step:      min(int(burst)/4, nodeBandwidthMaxStep),
		done:      make(chan struct{}),
		tokens:    burst,
		udpTokens: burst / 2,
		last:      time.Now(),
	}
}

// close 叫醒并结束所有在等令牌的 TCP 读写（入站关闭时调）；nil 安全、可重复调。
func (b *nodeBandwidth) close() {
	if b == nil {
		return
	}
	b.closeOnce.Do(func() { close(b.done) })
}

func (b *nodeBandwidth) refillLocked(now time.Time) {
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(b.burst, b.tokens+elapsed*b.rate)
		b.udpTokens = min(b.burst/2, b.udpTokens+elapsed*b.rate/2)
	}
	b.last = now
}

// allowPacket 给一个 UDP 包扣令牌，从不等：欠账没到上限、且（有 TCP 在等时）UDP 份额没用完就放行
// （可以欠过一个包），否则丢。
func (b *nodeBandwidth) allowPacket(n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked(time.Now())
	if b.tokens <= -b.debt || (b.udpTokens <= 0 && b.queue.Len() > 0) {
		return false
	}
	b.tokens -= float64(n)
	b.udpTokens = max(b.udpTokens-float64(n), -b.burst/2)
	return true
}

// bwTicket 是排队等额度的一次 TCP 读写（n ≤ step）。turn 在它排到队首时关上；elem 出队后为 nil。
type bwTicket struct {
	n    int
	elem *list.Element
	turn chan struct{}
}

// enqueue 取 n 字节：队列空且余额 ≥ 0 就直接扣下返回 nil；否则排到队尾，返回票。
func (b *nodeBandwidth) enqueue(n int) *bwTicket {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked(time.Now())
	if b.queue.Len() == 0 && b.tokens >= 0 {
		b.tokens -= float64(n)
		return nil
	}
	t := &bwTicket{n: n, turn: make(chan struct{})}
	if t.elem = b.queue.PushBack(t); b.queue.Front() == t.elem {
		close(t.turn)
	}
	return t
}

// poll 看票能不能取：在队首且余额 ≥ 0 就整块扣下（可扣成负数）、出队，返回 (true, 0)；在队首但余额不够返回
// 要等多久；不在队首返回 (false, 0)，等 turn。
func (b *nodeBandwidth) poll(t *bwTicket) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.queue.Front() != t.elem {
		return false, 0
	}
	b.refillLocked(time.Now())
	if b.tokens >= 0 {
		b.tokens -= float64(t.n)
		b.removeLocked(t)
		return true, 0
	}
	// 至少睡 1ms：差得极少时别空转。
	return false, max(time.Duration(-b.tokens/b.rate*float64(time.Second)), time.Millisecond)
}

// leave 把被打断的票移出队列。
func (b *nodeBandwidth) leave(t *bwTicket) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeLocked(t)
}

// removeLocked 出队；出队的是队首时把下一个叫成队首。每张票只在成为队首时关一次 turn（队首只往后移）。
func (b *nodeBandwidth) removeLocked(t *bwTicket) {
	if t.elem == nil {
		return
	}
	head := b.queue.Front() == t.elem
	b.queue.Remove(t.elem)
	t.elem = nil
	if next := b.queue.Front(); head && next != nil {
		close(next.Value.(*bwTicket).turn)
	}
}

// limitTCP 给上游 TCP 连接套上总带宽；b 为 nil 或连接为 nil 时原样返回。
func limitTCP(conn net.Conn, b *nodeBandwidth) net.Conn {
	if b == nil || conn == nil {
		return conn
	}
	return &bandwidthConn{Conn: conn, bw: b, wake: make(chan struct{})}
}

// limitUDP 给上游 UDP 会话套上总带宽；b 为 nil 或会话为 nil 时原样返回。
func limitUDP(conn net.PacketConn, b *nodeBandwidth) net.PacketConn {
	if b == nil || conn == nil {
		return conn
	}
	return &bandwidthPacketConn{PacketConn: conn, bw: b}
}

// bandwidthConn 读写两个方向共用入站的总带宽桶。等令牌时记着自己的读写截止时间与关闭状态，
// 改截止时间、Close 都会叫醒正在等的读写（net.Conn 的约定：截止时间对进行中的调用同样生效）。
type bandwidthConn struct {
	net.Conn
	bw *nodeBandwidth

	mu            sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time
	closed        bool
	wake          chan struct{} // 改截止时间或关闭时关上并换新

	// readMu 串行化 Read（net.Conn 允许并发调用 Read，同 crypto/tls 的 Conn）。只有 Read 拿它：改截止时间、
	// Close 不拿，照样叫得醒在等额度的 Read。held 是被打断的那次 Read 从底层读到、还没交出的数据，heldErr 是
	// 底层那次 Read 一起返回的错误（交完 held 再给），都由 readMu 保护。
	readMu  sync.Mutex
	held    []byte
	heldErr error
}

func (c *bandwidthConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if len(c.held) > 0 {
		n := min(len(p), len(c.held))
		if err := c.wait(n, false); err != nil {
			if errors.Is(err, net.ErrClosed) {
				c.held, c.heldErr = nil, nil // 连接或入站关了：留着的直接丢，不计费
			}
			return 0, err
		}
		copy(p, c.held[:n])
		if c.held = c.held[n:]; len(c.held) > 0 {
			return n, nil
		}
		err := c.heldErr
		c.held, c.heldErr = nil, nil
		return n, err
	}
	n, err := c.Conn.Read(p[:min(len(p), c.bw.step)])
	if n == 0 {
		return 0, err
	}
	if waitErr := c.wait(n, false); waitErr != nil {
		// 没取到额度就不交出：留到下次，免得被打断的读无账放行；关了就不留。
		if !errors.Is(waitErr, net.ErrClosed) {
			c.held, c.heldErr = append([]byte(nil), p[:n]...), err
		}
		return 0, waitErr
	}
	return n, err
}

func (c *bandwidthConn) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		step := min(len(p)-written, c.bw.step)
		if err := c.wait(step, true); err != nil {
			return written, err
		}
		n, err := c.Conn.Write(p[written : written+step])
		written += n
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// wait 取 n（≤ step）字节的额度，直到取到、连接关闭、入站关闭或截止时间到。每一轮先看连接是否已终止
// （连接或入站关了、截止时间过了）再取，已终止就不取；被打断时出队。
func (c *bandwidthConn) wait(n int, write bool) error {
	var t *bwTicket
	for {
		c.mu.Lock()
		closed, wake := c.closed, c.wake
		deadline := c.readDeadline
		if write {
			deadline = c.writeDeadline
		}
		c.mu.Unlock()
		left := time.Duration(-1) // 没设截止时间
		if !deadline.IsZero() {
			left = max(time.Until(deadline), 0)
		}
		select {
		case <-c.bw.done:
			closed = true
		default:
		}
		if closed || left == 0 {
			if t != nil {
				c.bw.leave(t)
			}
			if closed {
				return net.ErrClosed
			}
			return os.ErrDeadlineExceeded
		}
		if t == nil {
			if t = c.bw.enqueue(n); t == nil {
				return nil
			}
		}
		granted, d := c.bw.poll(t)
		if granted {
			return nil
		}
		var turn <-chan struct{}
		if d == 0 {
			turn = t.turn // 不在队首：等轮到自己
		}
		if left > 0 && (d == 0 || left < d) {
			d = left
		}
		var timer *time.Timer
		var timerC <-chan time.Time
		if d > 0 {
			timer = time.NewTimer(d)
			timerC = timer.C
		}
		select {
		case <-timerC:
		case <-turn:
		case <-wake:
		case <-c.bw.done:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// kickLocked 叫醒正在等令牌的读写，让它们重新看截止时间与关闭状态。
func (c *bandwidthConn) kickLocked() {
	close(c.wake)
	c.wake = make(chan struct{})
}

func (c *bandwidthConn) Close() error {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.kickLocked()
	}
	c.mu.Unlock()
	return c.Conn.Close()
}

func (c *bandwidthConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline, c.writeDeadline = t, t
	c.kickLocked()
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *bandwidthConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadline = t
	c.kickLocked()
	c.mu.Unlock()
	return c.Conn.SetReadDeadline(t)
}

func (c *bandwidthConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeDeadline = t
	c.kickLocked()
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

// CloseWrite 把半关闭转给底层（见 halfclose.go）。
func (c *bandwidthConn) CloseWrite() error { return closeWriteOf(c.Conn) }

// bandwidthPacketConn 收发两个方向共用入站的总带宽桶，从不等令牌：超了欠账上限的包直接丢。
type bandwidthPacketConn struct {
	net.PacketConn
	bw *nodeBandwidth
}

func (c *bandwidthPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(p)
		if err != nil || n == 0 || c.bw.allowPacket(n) {
			return n, addr, err
		}
		// 超额：丢掉这个包接着收，调用方看到的就是一次丢包。
	}
}

func (c *bandwidthPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if !c.bw.allowPacket(len(p)) {
		return 0, nil // 超额丢包：返回 0，调用方按返回值记流量，丢的不计费
	}
	return c.PacketConn.WriteTo(p, addr)
}

// DomainResolver 转交底层（出站租约）的解析策略（outbound.DomainResolverProvider）：不转交时配了总带宽的入站，
// UDP 域名目标退回系统解析、不按 domain_strategy 挑族（resolveUDPAddr）。只交解析，不交 socket，不绕过桶。
func (c *bandwidthPacketConn) DomainResolver() outbound.DomainResolver {
	if p, ok := c.PacketConn.(outbound.DomainResolverProvider); ok {
		return p.DomainResolver()
	}
	return nil
}

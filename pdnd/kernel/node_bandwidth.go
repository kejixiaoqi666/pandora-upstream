package kernel

import (
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/core"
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
//   - TCP 只在余额 ≥ 0 时取，一次整块扣 step 以内（可以扣成负数），之后别的 TCP 读写都要等余额回到 0。
//     所以 TCP 最多让余额欠一个 step，与连接数无关。谁先醒谁先取，每条连接每轮取一块，一次取得多的
//     不会被取得少的挤掉（同 rate.Limiter 的先来先得）。取到之前睡，睡可被连接关闭、读写截止时间、入站关闭打断。
//     写：先取后写，被打断时这一段既没写出去也没扣。
//     读：先从底层读（最多一个 step：数据已在内核缓冲里，拖着不读只会让对端重传），再取；被打断时这次 Read
//     返回 0 与错误，读到的数据留在连接里（held），下次 Read 先取额度再按顺序交出，不丢不重复。连接关掉时
//     留下的数据直接丢：没扣过额度，也没交给调用方，不计费。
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
	// tcpWaiting 是正在睡着等令牌的 TCP 读写数；大于 0 时 UDP 受 udpTokens 约束。
	tcpWaiting atomic.Int32

	mu     sync.Mutex
	tokens float64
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
	if b.tokens <= -b.debt || (b.udpTokens <= 0 && b.tcpWaiting.Load() > 0) {
		return false
	}
	b.tokens -= float64(n)
	b.udpTokens = max(b.udpTokens-float64(n), -b.burst/2)
	return true
}

// takeStream 给 TCP 取 n（≤ step）字节：余额 ≥ 0 就整块扣下（可扣成负数）返回 0，否则返回要等多久（不扣）。
func (b *nodeBandwidth) takeStream(n int) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked(time.Now())
	if b.tokens >= 0 {
		b.tokens -= float64(n)
		return 0
	}
	// 至少睡 1ms：差得极少时别空转。
	return max(time.Duration(-b.tokens/b.rate*float64(time.Second)), time.Millisecond)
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

	// held 是被打断的那次 Read 从底层读到、还没交出的数据，heldErr 是底层那次 Read 一起返回的错误
	// （交完 held 再给）。只有 Read 碰它们（Read 不并发调用，同 io.Reader 惯例）。
	held    []byte
	heldErr error
}

func (c *bandwidthConn) Read(p []byte) (int, error) {
	if len(c.held) > 0 {
		n := min(len(p), len(c.held))
		if err := c.wait(n, false); err != nil {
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
		// 没取到额度就不交出：留到下次，免得被打断的读无账放行。
		c.held, c.heldErr = append([]byte(nil), p[:n]...), err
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

// wait 取 n（≤ step）字节的额度，直到取到、连接关闭、入站关闭或截止时间到。
func (c *bandwidthConn) wait(n int, write bool) error {
	for {
		d := c.bw.takeStream(n)
		if d == 0 {
			return nil
		}
		c.mu.Lock()
		closed, wake := c.closed, c.wake
		deadline := c.readDeadline
		if write {
			deadline = c.writeDeadline
		}
		c.mu.Unlock()
		if closed {
			return net.ErrClosed
		}
		if !deadline.IsZero() {
			left := time.Until(deadline)
			if left <= 0 {
				return os.ErrDeadlineExceeded
			}
			d = min(d, left)
		}
		if !c.sleep(d, wake) {
			return net.ErrClosed
		}
	}
}

// sleep 睡 d，或被 wake 提前叫醒；入站关闭时返回 false。睡着期间计入 tcpWaiting。
func (c *bandwidthConn) sleep(d time.Duration, wake <-chan struct{}) bool {
	c.bw.tcpWaiting.Add(1)
	defer c.bw.tcpWaiting.Add(-1)
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-wake:
	case <-c.bw.done:
		return false
	}
	return true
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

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
//   - TCP 只从正余额里取，一次最多 step，取不到就睡到够为止；睡可被连接关闭、读写截止时间、入站关闭打断。
//     TCP 不欠账，于是 UDP 的欠账额度就是留给它的余地：TCP 压满时余额在 0 附近，UDP 包到了照样能扣，
//     探测、语音、游戏这类小包不排在 TCP 后面。
//   - 有 TCP 在等时 UDP 最多拿一半：另记一个按 rate/2 回填的 UDP 份额，份额用完且有 TCP 在等就丢 UDP 包。
//     否则一个用户灌 UDP 就能把全入站的 TCP 饿死（实测 TCP 掉到 0）。没有 TCP 在等时不看份额，UDP 可以用满。
//   - 容量按速率缩放：burst 取 burstWindow 的量（至少 nodeBandwidthMinBurst），低速率下交互延迟不被大突发拖慢。
//
// 任意一段时间 T 内放出的字节不超过 rate·T + burst + debt + 一个最大 UDP 包。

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
	debt  float64 // UDP 最多欠多少；TCP 不欠
	step  int     // TCP 一次取多少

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

// takeStream 给 TCP 取 n（≤ step）字节：余额够就扣下返回 0，否则返回还要等多久（不扣）。
func (b *nodeBandwidth) takeStream(n int) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked(time.Now())
	if b.tokens >= float64(n) {
		b.tokens -= float64(n)
		return 0
	}
	// 至少睡 1ms：差得极少时别空转。
	return max(time.Duration((float64(n)-b.tokens)/b.rate*float64(time.Second)), time.Millisecond)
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
}

func (c *bandwidthConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		// 先收下再等：数据已在内核缓冲里，拖着不读只会让对端重传。等被打断时数据照样交出去。
		if waitErr := c.wait(n, false); waitErr != nil && err == nil {
			err = waitErr
		}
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

// wait 按 step 分段取 n 字节的令牌，直到取够、连接关闭、入站关闭或截止时间到。
func (c *bandwidthConn) wait(n int, write bool) error {
	for n > 0 {
		step := min(n, c.bw.step)
		for {
			d := c.bw.takeStream(step)
			if d == 0 {
				break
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
		n -= step
	}
	return nil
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
		return len(p), nil // 超额丢包，对调用方与链路上丢包一样
	}
	return c.PacketConn.WriteTo(p, addr)
}

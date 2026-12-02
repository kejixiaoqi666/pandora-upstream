package kernel

import (
	"context"
	"net"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/confnum"
	"golang.org/x/time/rate"
)

// 节点总带宽上限（升级计划批 2b）。
//
// 面板配置文档顶层 bandwidth_limit_mbps（Mbps，1–nodeBandwidthMaxMbps，没给 = 不限）是这个入站
// 全部用户合计的速度上限，上下行合计。与按用户限速（core/ratelimit.go）各管各的、叠加生效：
// 用户桶管「一个人最多多快」，这个桶管「整台入站最多多快」。
//
// # 为什么挂在统一出口、包上游连接
//
// 总量不需要知道是哪个用户，所以不必进各适配器：routedDataPlane 拨出的上游 TCP 连接与 UDP 会话
// 套一层共用的令牌桶即可，18 个协议一处改完。代价是套了的连接不再 splice（tcpConnOf 认不出包装），
// 只在配了上限的入站上发生；没配时 limitTCP / limitUDP 原样返回，零开销。
//
// # 桶容量
//
// 取 20 ms 的量与 256 KiB 的大者：容量太小时大量连接各取一小块，挤在同一把锁上；太大则短时突发偏离上限。
// 一次读写超过容量时分段等（waitBandwidth），不会因「要的比桶还大」报错。

// nodeBandwidthMaxMbps 是总带宽上限的最大取值（100 Gbps），与面板 protocol.BandwidthLimitMax 同值。
const nodeBandwidthMaxMbps = 100_000

// nodeBandwidthMbps 取面板配置文档里的 bandwidth_limit_mbps；没给、不是 1 到上限的整数都当不限（0）。
func nodeBandwidthMbps(cfg *core.InboundConfig) int {
	if cfg == nil {
		return 0
	}
	return envelopeLimit(cfg.Raw["bandwidth_limit_mbps"], nodeBandwidthMaxMbps)
}

// envelopeLimit 读配置文档顶层的限速类整数（1 到 max），其余一律当不限（0）。
// 面板下发的文档按 UseNumber 解码，数字是 json.Number；落盘缓存是 float64；测试里是 int——都经 confnum 归一。
// 面板只下发数字，字符串不认，免得把写错的配置当成生效。
func envelopeLimit(raw any, max int) int {
	if _, text := raw.(string); text {
		return 0
	}
	n, ok := confnum.Int(raw)
	if !ok || n < 1 || n > max {
		return 0
	}
	return n
}

// newNodeBandwidth 按入站配置建总带宽令牌桶；不限时返回 nil。
func newNodeBandwidth(cfg *core.InboundConfig) *rate.Limiter {
	mbps := nodeBandwidthMbps(cfg)
	if mbps <= 0 {
		return nil
	}
	perSecond := float64(mbps) * 1_000_000 / 8
	burst := int(perSecond / 50)
	if burst < 256*1024 {
		burst = 256 * 1024
	}
	return rate.NewLimiter(rate.Limit(perSecond), burst)
}

// waitBandwidth 等 n 字节的令牌；超过桶容量时分段等。
func waitBandwidth(l *rate.Limiter, n int) error {
	burst := l.Burst()
	for n > 0 {
		step := n
		if step > burst {
			step = burst
		}
		if err := l.WaitN(context.Background(), step); err != nil {
			return err
		}
		n -= step
	}
	return nil
}

// limitTCP 给上游 TCP 连接套上总带宽；l 为 nil 或连接为 nil 时原样返回。
func limitTCP(conn net.Conn, l *rate.Limiter) net.Conn {
	if l == nil || conn == nil {
		return conn
	}
	return &bandwidthConn{Conn: conn, limiter: l}
}

// limitUDP 给上游 UDP 会话套上总带宽；l 为 nil 或会话为 nil 时原样返回。
// 套了以后上游的批量收发接口被挡住，转发退回逐包收发（只在配了上限的入站上）。
func limitUDP(conn net.PacketConn, l *rate.Limiter) net.PacketConn {
	if l == nil || conn == nil {
		return conn
	}
	return &bandwidthPacketConn{PacketConn: conn, limiter: l}
}

// bandwidthConn 读写两个方向共用入站的总带宽桶。
type bandwidthConn struct {
	net.Conn
	limiter *rate.Limiter
}

func (c *bandwidthConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		// 先收下再等：数据已在内核缓冲里，拖着不读只会让对端重传。
		if waitErr := waitBandwidth(c.limiter, n); waitErr != nil && err == nil {
			err = waitErr
		}
	}
	return n, err
}

func (c *bandwidthConn) Write(p []byte) (int, error) {
	if err := waitBandwidth(c.limiter, len(p)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// CloseWrite 把半关闭转给底层（内嵌接口不会提升底层的 CloseWrite）。
func (c *bandwidthConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return net.ErrClosed
}

// bandwidthPacketConn 收发两个方向共用入站的总带宽桶。
type bandwidthPacketConn struct {
	net.PacketConn
	limiter *rate.Limiter
}

func (c *bandwidthPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(p)
	if n > 0 {
		if waitErr := waitBandwidth(c.limiter, n); waitErr != nil && err == nil {
			err = waitErr
		}
	}
	return n, addr, err
}

func (c *bandwidthPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if err := waitBandwidth(c.limiter, len(p)); err != nil {
		return 0, err
	}
	return c.PacketConn.WriteTo(p, addr)
}

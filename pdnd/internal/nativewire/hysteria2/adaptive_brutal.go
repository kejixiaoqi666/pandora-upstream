package hysteria2

import (
	"context"
	"sync"
	"time"

	"github.com/sagernet/quic-go"
	hyCC "github.com/sagernet/sing-quic/hysteria/congestion"
	"github.com/sagernet/sing/common/logger"
)

// brutalRTTFactor / brutalRTTGrace：平滑 RTT 超过基准的 3 倍、且比基准多 20ms 以上，
// 才认为 Brutal 的目标速率把队列灌满了。
//
// 不用 PacketsLost 判：2026-11-11 本机实测（虚报 10Gbps、线路 100Mbps）里
// ConnectionStats.PacketsLost 恒为 0，BrutalSender 不参与丢包统计这条链；RTT 才是
// 队列堆积的直接信号。
const (
	brutalRTTFactor = 3.0
	brutalRTTGrace  = 20 * time.Millisecond
	// brutalWarmup 是采样基准 RTT 的窗口：连接刚开始握手、MTU 探测期间 RTT 还在收敛。
	brutalWarmup = 2 * time.Second
)

// brutalController 让 Brutal 的目标速率跟链路实测走。
//
// 上游 BrutalSender 只在构造时接收 bps（sing-quic v0.6.1 的
// hysteria/congestion/brutal.go 没有运行时改速率的导出方法），所以每次调整
// 都用 Conn.SetCongestionControl 重建。认证在 connAccess 内只成功一次，
// 同一条连接不会出现两个 controller。
type brutalController struct {
	mu       sync.Mutex
	conn     *quic.Conn
	declared uint64 // 当前允许的上限：min(客户端声明, 节点上行, 服务端策略, 每用户份额)
	minBPS   uint64
	probe    time.Duration
	debug    bool
	logger   logger.Logger

	cur       uint64
	stable    uint64 // 上次稳定下来的目标：探测打满队列时回落到它，不再乘 0.7
	baseRTT   time.Duration
	started   time.Time
	lastLog   time.Time
	nextProbe time.Time
}

func newBrutalController(conn *quic.Conn, declared, minBPS uint64,
	probe time.Duration, debug bool, lg logger.Logger) *brutalController {
	now := time.Now()
	return &brutalController{
		conn: conn, declared: declared, minBPS: minBPS,
		probe: probe, debug: debug, logger: lg,
		cur: declared, stable: declared, started: now, nextProbe: now.Add(probe),
	}
}

// run 每秒采一次连接统计，直到服务关闭或这条连接结束。
// 连接生命周期用 quic.Conn.Context()，不用 serverSession.connDone：
// 后者只在 closeWithError 里关闭，正常收流结束时不会触发。
func (c *brutalController) run(serviceCtx, connCtx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-serviceCtx.Done():
			return
		case <-connCtx.Done():
			return
		case at := <-ticker.C:
			c.tick(at)
		}
	}
}

// setDeclared 在每用户份额变化时调整上限：只会往低处压，回升留给试探周期。
// 与 tick 共用一把锁，避免两边同时重建 BrutalSender。
func (c *brutalController) setDeclared(declared uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.declared = declared
	if c.stable > declared {
		c.stable = declared
	}
	if c.cur > declared {
		c.cur = declared
		c.conn.SetCongestionControl(hyCC.NewBrutalSender(declared, c.debug, c.logger))
	}
}

func (c *brutalController) tick(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.conn.ConnectionStats()
	rtt := st.SmoothedRTT
	if rtt <= 0 {
		return
	}
	if c.baseRTT == 0 || rtt < c.baseRTT {
		c.baseRTT = rtt
	}
	if now.Sub(c.started) < brutalWarmup {
		return
	}
	if target, stable, apply := decideBrutal(c.cur, c.declared, c.minBPS, c.stable,
		rtt, c.baseRTT, now, c.nextProbe); apply {
		c.conn.SetCongestionControl(hyCC.NewBrutalSender(target, c.debug, c.logger))
		c.cur = target
		c.stable = stable
		c.nextProbe = now.Add(c.probe)
		c.logger.Debug("brutal adaptive: target=", target, " declared=", c.declared,
			" rtt=", rtt, " base_rtt=", c.baseRTT)
	}
	if c.debug && now.Sub(c.lastLog) >= 10*time.Second {
		c.lastLog = now
		c.logger.Debug("brutal stats: rtt=", rtt, " base_rtt=", c.baseRTT,
			" target=", c.cur, " bytes_out=", st.BytesSent)
	}
}

// decideBrutal 是纯决策，单测直接覆盖：
// RTT 明显高于基准（队列灌满）时，如果当前目标高于上次稳定值，说明这次是
// 探测打满的队列，回落到稳定值（一次探测只丢一个周期）；稳定值本身也灌满
// 队列，才把目标乘 0.7 并更新稳定值；
// RTT 正常 → 每 probe 周期试探 +10%，不超过 declared。
func decideBrutal(cur, declared, minBPS, stable uint64, rtt, baseRTT time.Duration,
	now, nextProbe time.Time) (uint64, uint64, bool) {
	floor := minBPS
	if floor == 0 {
		floor = 1
	}
	if stable == 0 || stable > declared {
		stable = cur
	}
	if baseRTT > 0 && float64(rtt) > float64(baseRTT)*brutalRTTFactor && rtt > baseRTT+brutalRTTGrace {
		if cur > stable {
			return stable, stable, true
		}
		target := uint64(float64(cur) * 0.7)
		if target < floor {
			target = floor
		}
		if target < cur {
			return target, target, true
		}
		return cur, cur, false
	}
	if now.After(nextProbe) && cur < declared {
		target := uint64(float64(cur) * 1.1)
		if target > declared {
			target = declared
		}
		if target > cur {
			return target, stable, true
		}
	}
	return cur, stable, false
}

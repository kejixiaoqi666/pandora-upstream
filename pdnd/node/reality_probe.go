package node

import (
	"context"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// REALITY 目标站自测：节点从本机对 security=reality 入站的 dest（SNI 用入站自己的 server name）握手，
// 看站点协商到的 TLS 版本、ALPN 与密钥交换组。REALITY 合成的握手照抄目标站的选择，站点不支持
// X25519MLKEM768 时客户端就协商不到后量子组；同一站点在不同地区的 CDN 边缘表现不同，所以只能在节点上测。
// 结果随心跳的 NodeRuntime.reality_target 上报，面板后台节点详情里显示。
//
// 调度在内务节拍里做（主循环 goroutine）：入站装上后第一个节拍就测，之后每 6 小时（±10%）再测；
// 同一台服务器上 (dest, SNI) 相同的入站只测一份；同时至多 4 个在测。握手在后台 goroutine 里跑，
// 结果经 realityDone 回主循环，状态不加锁。

const (
	realityProbeInterval    = 6 * time.Hour
	realityProbeConcurrency = 4
)

// 失败原因码（RealityTargetStatus.error_code）；面板前端的中文文案跟着它。
const (
	realityErrDialFailed = "dial_failed"
	realityErrTLSFailed  = "tls_failed"
	realityErrNotTLS13   = "not_tls13"
	realityErrTimeout    = "timeout"
)

// RealityProbeResult 是一次目标站自测的结果。ErrorCode 非空时其余字段无意义（not_tls13 时照实填）。
type RealityProbeResult struct {
	ErrorCode string
	TLS13     bool
	// HybridOnlyOK：只带 X25519MLKEM768 一个 key share 也能握手成功
	HybridOnlyOK bool
	// SelectedGroup：同时带 X25519MLKEM768 与 X25519 时站点选的组（TLS 命名组编号）
	SelectedGroup uint16
	H2            bool
	// Handshake：混合 + X25519 那次握手的耗时（含 TCP 建连）
	Handshake time.Duration
}

// RealityProbeFunc 对目标站 dest（host:port）以 sni 做握手自测；ctx 取消时尽快返回。
type RealityProbeFunc func(ctx context.Context, dest, sni string) RealityProbeResult

type realityKey struct{ dest, sni string }

type realityOutcome struct {
	key realityKey
	res RealityProbeResult
}

type realityResult struct {
	res       RealityProbeResult
	checkedAt time.Time
}

// realityProber 是自测的调度状态，只在主循环里读写（done 除外）。
type realityProber struct {
	probe   RealityProbeFunc
	last    map[realityKey]realityResult
	due     map[realityKey]time.Time
	running map[realityKey]bool
	// done 的容量等于并发上限：在测的每个至多回一条，主循环退出后后台 goroutine 也不会卡住。
	done chan realityOutcome
}

func newRealityProber(probe RealityProbeFunc) *realityProber {
	if probe == nil {
		probe = defaultRealityProbe
	}
	return &realityProber{
		probe:   probe,
		last:    make(map[realityKey]realityResult),
		due:     make(map[realityKey]time.Time),
		running: make(map[realityKey]bool),
		done:    make(chan realityOutcome, realityProbeConcurrency),
	}
}

// realityKey 是节点在服务的配置里的 REALITY 目标；没在服务或不是 REALITY 时 ok 为假。
func (n *Node) realityKey() (realityKey, bool) {
	if !n.started || n.activeConfig == nil {
		return realityKey{}, false
	}
	dest, sni, ok := core.InboundRealityTarget(n.activeConfig)
	return realityKey{dest: dest, sni: sni}, ok
}

// realityHousekeeping 在内务节拍里调：丢掉不再有入站用的结果，到点的目标起后台自测。
func (s *Server) realityHousekeeping(now time.Time) {
	r := s.reality
	wanted := make(map[realityKey]bool)
	for _, id := range s.order {
		if n := s.nodes[id]; n != nil {
			if key, ok := n.realityKey(); ok {
				wanted[key] = true
			}
		}
	}
	for key := range r.due {
		if !wanted[key] {
			delete(r.due, key)
			delete(r.last, key)
		}
	}
	ctx := s.runCtx
	if ctx == nil {
		ctx = context.Background()
	}
	// 按节点顺序起，名额不够时先装的节点先测
	for _, id := range s.order {
		n := s.nodes[id]
		if n == nil || len(r.running) >= realityProbeConcurrency {
			continue
		}
		key, ok := n.realityKey()
		if !ok || r.running[key] {
			continue
		}
		if due, seen := r.due[key]; seen && now.Before(due) {
			continue
		}
		r.running[key] = true
		r.due[key] = now.Add(panel.Jitter(realityProbeInterval))
		probe, done := r.probe, r.done
		go func() { done <- realityOutcome{key: key, res: probe(ctx, key.dest, key.sni)} }()
	}
}

// onRealityDone 收一次自测的结果（主循环里调）。测的过程中入站已不再用这个目标的，结果丢掉。
func (s *Server) onRealityDone(out realityOutcome) {
	r := s.reality
	delete(r.running, out.key)
	if _, wanted := r.due[out.key]; !wanted {
		return
	}
	prev, had := r.last[out.key]
	r.last[out.key] = realityResult{res: out.res, checkedAt: s.clock()}
	if had && prev.res.ErrorCode == out.res.ErrorCode && prev.res.HybridOnlyOK == out.res.HybridOnlyOK {
		return
	}
	log := s.log.With("dest", out.key.dest, "sni", out.key.sni)
	if out.res.ErrorCode != "" {
		log.Warn("REALITY 目标站自测失败，客户端连这个入站可能握手不上或特征异常", "原因", out.res.ErrorCode)
		return
	}
	log.Info("REALITY 目标站自测", "后量子", out.res.HybridOnlyOK, "选的组", out.res.SelectedGroup,
		"h2", out.res.H2, "耗时", out.res.Handshake.Round(time.Millisecond))
}

// realityStatus 是心跳里这个节点的 NodeRuntime.reality_target；不是 REALITY 或还没测过时为 nil。
func (s *Server) realityStatus(n *Node) *nodev1.RealityTargetStatus {
	key, ok := n.realityKey()
	if !ok {
		return nil
	}
	got, ok := s.reality.last[key]
	if !ok {
		return nil
	}
	ms := got.res.Handshake.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	return &nodev1.RealityTargetStatus{
		CheckedAtUnix: got.checkedAt.Unix(),
		ErrorCode:     got.res.ErrorCode,
		Tls13:         got.res.TLS13,
		HybridOnlyOk:  got.res.HybridOnlyOK,
		SelectedGroup: uint32(got.res.SelectedGroup),
		H2:            got.res.H2,
		HandshakeMs:   uint32(min(ms, 1<<31)),
	}
}

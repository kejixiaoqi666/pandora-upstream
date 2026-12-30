package node

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/aegispanel/nodeapi/defrules"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// 防御层上报（特性 defense_v1，DESIGN 第 4 节）。
//
// 上报节拍里把内核防御层这一窗口的 (来源, 场景, 入站) 聚合取出来，封成一份 DefenseReport 发给面板。
// 报告是尽力而为的：没连着、面板没声明 defense_v1、发送队列满，都不阻塞热路径，也不让任何东西无界增长：
// 待发队列最多 defensePendingMax 份，满了丢最旧的并计入 dropped_buckets；一份报告至多 defenseMaxBucketsPerReport
// 个桶（按计数从大到小取，多出的计入 dropped_buckets）。面板按 (boot_id, batch_seq) 去重，重发是安全的。
// 内容只有来源键、场景编号、计数、时间与入站标签，不含用户标识、口令或载荷（DESIGN I9）。

const (
	defensePendingMax          = 8
	defenseMaxBucketsPerReport = 2000
	// defenseIdleReportEvery 是窗口里什么都没发生时，隔多久仍发一份只带统计的报告（让面板看到「防御层在线、模式是什么」）。
	defenseIdleReportEvery = 5 * time.Minute
)

// defenseSender 是 Link 的可选扩展：*panel.Session 实现它，测试里的旧假链接不必改。
type defenseSender interface {
	SendDefenseReport(*nodev1.DefenseReport) bool
}

type defenseReporter struct {
	bootID  string
	seq     uint64
	pending []*nodev1.DefenseReport
	// carriedDrops 是被挤出待发队列、还没写进任何一份报告的桶数。
	carriedDrops uint64
	lastSent     time.Time
	// 只给测试读。
	droppedReports uint64
}

func newDefenseReporter() *defenseReporter {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return &defenseReporter{bootID: hex.EncodeToString(b[:])}
}

// onWelcomeDefense 记下当前流是否协商了 defense_v1。
func (s *Server) onWelcomeDefense(w *nodev1.Welcome) {
	s.defenseNegotiated = slices.Contains(w.GetFeatures(), panel.FeatureDefense)
}

// reportDefense 在上报节拍里调用：取窗口、入队、尽量发出去。
func (s *Server) reportDefense() {
	if !s.defenseNegotiated {
		return
	}
	dr, ok := s.kernel.(core.DefenseReporter)
	if !ok {
		return
	}
	now := s.now()
	w := dr.DrainDefenseWindow(s.serverID, now)
	d := s.defense
	if d.lastSent.IsZero() {
		d.lastSent = now
	}
	if len(w.Buckets) > 0 || w.Dropped > 0 || now.Sub(d.lastSent) >= defenseIdleReportEvery {
		d.enqueue(w, now)
	}
	s.flushDefense()
}

func (d *defenseReporter) enqueue(w core.DefenseWindow, now time.Time) {
	d.seq++
	rep := &nodev1.DefenseReport{
		BootId:            d.bootID,
		BatchSeq:          d.seq,
		WindowStartUnixMs: w.Start.UnixMilli(),
		WindowEndUnixMs:   w.End.UnixMilli(),
		DroppedBuckets:    w.Dropped + d.carriedDrops,
		Stats:             statsToProto(w.Stats),
	}
	d.carriedDrops = 0
	buckets := w.Buckets
	if len(buckets) > defenseMaxBucketsPerReport {
		rep.DroppedBuckets += uint64(len(buckets) - defenseMaxBucketsPerReport)
		buckets = buckets[:defenseMaxBucketsPerReport]
	}
	rep.Buckets = make([]*nodev1.DefenseBucket, 0, len(buckets))
	for _, b := range buckets {
		rep.Buckets = append(rep.Buckets, &nodev1.DefenseBucket{
			Source:        b.Source,
			Scenario:      nodev1.DefenseScenario(b.Scenario),
			Count:         b.Count,
			FirstUnixMs:   b.First.UnixMilli(),
			LastUnixMs:    b.Last.UnixMilli(),
			Inbound:       b.Inbound,
			Level:         uint32(b.Level),
			Authenticated: b.Authenticated,
			ObserveOnly:   b.ObserveOnly,
			PortPairs:     b.PortPairs,
			PortSame:      b.PortSame,
			PortSeq:       b.PortSeq,

			Detail:              uint32(b.Detail),
			DistinctCredentials: uint32(b.DistinctCredentials),
			Infrastructure:      b.Infrastructure,
		})
	}
	d.pending = append(d.pending, rep)
	for len(d.pending) > defensePendingMax {
		d.carriedDrops += uint64(len(d.pending[0].Buckets)) + d.pending[0].DroppedBuckets
		d.droppedReports++
		d.pending = d.pending[1:]
	}
	d.lastSent = now
}

func (s *Server) flushDefense() {
	if !s.connected || s.link == nil {
		return
	}
	sender, ok := s.link.(defenseSender)
	if !ok {
		return
	}
	d := s.defense
	for len(d.pending) > 0 {
		if !sender.SendDefenseReport(d.pending[0]) {
			s.log.Debug("防御上报没发出去，留待下个节拍", "待发份数", len(d.pending))
			return
		}
		d.pending = d.pending[1:]
	}
}

func statsToProto(st core.DefenseStats) *nodev1.DefenseStats {
	return &nodev1.DefenseStats{
		ThrottledHandshakes: st.ThrottledHandshakes,
		RefusedFallbacks:    st.RefusedFallbacks,
		Tarpitted:           st.Tarpitted,
		UdpObserved:         st.UDPObserved,
		WouldDegrade:        st.WouldDegrade,
		WouldTarpit:         st.WouldTarpit,
		DegradedEvents:      st.DegradedEvents,
		TrackedSources:      st.TrackedSources,
		Mode:                st.Mode,
		Panics:              st.Panics,
		Tripped:             st.Tripped,

		EffectiveLevels:         st.EffectiveLevels,
		AppliedSettingsRevision: st.AppliedSettingsRevision,

		AppliedRulesSeq: st.AppliedRulesSeq,
		RulesActive:     st.RulesActive,
		RulesRejected:   st.RulesRejected,
		BreakerTrips:    st.BreakerTrips,
		RuleDrops:       st.RuleDrops,
		WouldRuleDrop:   st.WouldRuleDrop,
		GreyApplied:     st.GreyApplied,
		WouldGrey:       st.WouldGrey,

		KernelFw:          st.KernelFW,
		KernelFwScanFlags: st.KernelFWScanFlags,
	}
}

// onDefenseSettings 把面板下发的开关设置应用到内核防御层。没协商 defense_v1 的流上收到的忽略；
// 内核没有防御层、设置不合法都只记日志，原有设置保持不变（节点不因为面板发来坏数据而改变行为）。
func (s *Server) onDefenseSettings(d *nodev1.DefenseSettings) {
	if !s.defenseNegotiated || d == nil {
		return
	}
	dc, ok := s.kernel.(core.DefenseController)
	if !ok {
		return
	}
	err := dc.ApplyPanelDefense(s.serverID, core.PanelDefenseSettings{
		Revision: d.GetRevision(), Mode: d.GetMode(),
		Level2: d.GetLevel2(), Level3: d.GetLevel3(), Level4: d.GetLevel4(), Level5: d.GetLevel5(),
	})
	if err != nil {
		s.log.Warn("面板下发的防御开关不合法，已忽略", "revision", d.GetRevision(), "err", err)
		return
	}
	s.log.Info("已应用面板的防御开关", "revision", d.GetRevision(), "总开关", d.GetMode(),
		"L2", d.GetLevel2(), "L3", d.GetLevel3(), "L4", d.GetLevel4(), "L5", d.GetLevel5())
}

// onDefenseRules 把面板下发的规则包交给内核：验签、断路器、换表都在内核里。没协商 defense_v1 的流上收到的忽略；
// 任何失败只记日志，旧规则保持不变（节点不因为面板发来坏数据而改变行为）。seq 不新的重发只记调试日志。
func (s *Server) onDefenseRules(d *nodev1.DefenseRules) {
	if !s.defenseNegotiated || d == nil {
		return
	}
	dc, ok := s.kernel.(core.DefenseRuleController)
	if !ok {
		return
	}
	res, err := dc.ApplyPanelRules(s.serverID, core.PanelDefenseRules{
		Bundle: d.GetBundle(), Signature: d.GetSignature(), KeyID: d.GetKeyId(), PublicKey: d.GetPublicKey(),
	})
	var breaker *defrules.BreakerError
	switch {
	case errors.Is(err, defrules.ErrStale):
		s.log.Debug("规则包不比当前的新，已忽略", "key_id", d.GetKeyId())
	case errors.Is(err, defrules.ErrNeedSnapshot):
		s.log.Warn("规则增量与当前版本对不上，等面板发快照", "key_id", d.GetKeyId())
	case errors.As(err, &breaker):
		// 断路器的错误文本里带命中来源的完整 IP（都是近期认证成功的用户）。日志里只留网段，口径见 core.MaskIP。
		s.log.Warn("面板下发的规则包被断路器拒收，旧规则保持不变", "key_id", d.GetKeyId(),
			"命中来源数", breaker.Hits, "近期认证成功的来源数", breaker.Sources, "命中来源所在网段", maskedNetworks(breaker.Sample))
	case err != nil:
		s.log.Warn("面板下发的规则包被拒收，旧规则保持不变", "key_id", d.GetKeyId(), "err", err)
	case len(d.GetBundle()) > 0 && res.Rules == 0:
		s.log.Warn("面板防御规则仅缓存，未下发子进程（当前子进程不支持按级别加载）", "seq", res.Seq)
	case len(d.GetBundle()) > 0:
		s.log.Info("已应用面板的防御规则", "seq", res.Seq, "规则数", res.Rules, "新增", res.Added, "删除", res.Removed)
	}
}

// maskedNetworks 把来源 IP 换成网段写法并去重，供日志用。
func maskedNetworks(ips []netip.Addr) []string {
	nets := make([]string, 0, len(ips))
	for _, ip := range ips {
		if n := core.MaskIP(ip); n != "" && !slices.Contains(nets, n) {
			nets = append(nets, n)
		}
	}
	return nets
}

package node

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/access"
	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// 访问留证上报（特性 access_v1，docs/pdnd-access-log.md）。
//
// 留证已经由内核的记录器落在本地文件里；这里只是把「还没确认交付」的窗口原样送给面板，不在节点上做任何判断或删减。
// 一次只有一份在途：收到 AccessAck 才推进本地游标并立刻发下一份；超时或断线就按同一游标重发。
// 因此同一个窗口可能到达面板多次，面板按 (服务器, 窗口起止) 去重。没有新窗口时隔一段时间发一份只带 stats 的报告，
// 让面板看到记录器是否健康（队列满、写盘失败、缺口）。
// 读文件和发送都在上报节拍里做，不碰转发路径；读不出来只记日志，留待下一拍。

const (
	// accessMaxBuckets 是一份上报最多装的桶数（窗口不拆，至少装一个窗口；记录器的封存阈值不超过它）。
	accessMaxBuckets = access.MaxSealBuckets
	// accessResendAfter 是在途的一份多久没收到 ack 就重发。
	accessResendAfter = 2 * time.Minute
	// accessIdleReportEvery 是没有新窗口时，隔多久仍发一份只带 stats 的报告。
	accessIdleReportEvery = 5 * time.Minute
)

// accessSender 是 Link 的可选扩展：*panel.Session 实现它，测试里的旧假链接不必改。
type accessSender interface {
	SendAccessReport(*nodev1.AccessReport) bool
}

type accessInflight struct {
	id      string
	cursor  access.Cursor
	windows bool
	sentAt  time.Time
}

type accessReporter struct {
	bootID   string
	seq      uint64
	inflight *accessInflight
	lastSent time.Time
}

func newAccessReporter() *accessReporter {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return &accessReporter{bootID: hex.EncodeToString(b[:])}
}

// onWelcomeAccess 记下当前流是否协商了 access_v1。
func (s *Server) onWelcomeAccess(w *nodev1.Welcome) {
	s.accessNegotiated = slices.Contains(w.GetFeatures(), panel.FeatureAccess)
	s.access.inflight = nil
}

// resetAccess 在流断开或身份失效时调用：在途的一份作废，重连后按游标重发。
func (s *Server) resetAccess() {
	s.accessNegotiated = false
	s.access.inflight = nil
}

// reportAccess 在上报节拍里调用：没有在途的一份就取下一批待交付窗口发出去。
func (s *Server) reportAccess() {
	if !s.accessNegotiated || !s.connected || s.link == nil {
		return
	}
	src, ok := s.kernel.(core.AccessReporter)
	if !ok {
		return
	}
	sender, ok := s.link.(accessSender)
	if !ok {
		return
	}
	a := s.access
	now := s.now()
	if a.inflight != nil && now.Sub(a.inflight.sentAt) < accessResendAfter {
		return
	}
	a.inflight = nil
	p, err := src.PendingAccess(accessMaxBuckets)
	if err != nil {
		s.log.Warn("读取访问留证失败，下个节拍再试", "err", err)
		return
	}
	if len(p.Windows) == 0 && !a.lastSent.IsZero() && now.Sub(a.lastSent) < accessIdleReportEvery {
		return
	}
	a.seq++
	rep := &nodev1.AccessReport{
		ReportId: fmt.Sprintf("a%s-%d", a.bootID, a.seq),
		Windows:  make([]*nodev1.AccessWindow, 0, len(p.Windows)),
		Stats:    accessStatsToProto(src.AccessStats()),
	}
	for _, w := range p.Windows {
		rep.Windows = append(rep.Windows, accessWindowToProto(w))
	}
	if !sender.SendAccessReport(rep) {
		s.log.Debug("访问留证上报没发出去，留待下个节拍")
		return
	}
	a.lastSent = now
	a.inflight = &accessInflight{id: rep.ReportId, cursor: p.Cursor, windows: len(p.Windows) > 0, sentAt: now}
}

// onAccessAck：面板已入库这一份。推进本地游标，立刻接着发下一份（积压多时不必等下个节拍）。
func (s *Server) onAccessAck(reportID string) {
	a := s.access
	if a.inflight == nil || a.inflight.id != reportID {
		return
	}
	in := a.inflight
	a.inflight = nil
	if in.windows {
		if src, ok := s.kernel.(core.AccessReporter); ok {
			if err := src.AckAccess(in.cursor); err != nil {
				s.log.Warn("记录访问留证游标失败，下次会重发已交付的窗口（面板会去重）", "err", err)
			}
		}
		s.reportAccess()
	}
}

func accessWindowToProto(w access.WindowData) *nodev1.AccessWindow {
	out := &nodev1.AccessWindow{
		StartUnixMs: w.Start,
		EndUnixMs:   w.End,
		Buckets:     make([]*nodev1.AccessBucket, 0, len(w.Buckets)),
	}
	for _, b := range w.Buckets {
		out.Buckets = append(out.Buckets, &nodev1.AccessBucket{
			Uid: b.UID, Src: b.Src, Inbound: b.In, Dst: b.Dst, Port: uint32(b.Port), Network: b.Net,
			Conns: b.Conns, Fail: b.Fail, FirstUnixMs: b.First, LastUnixMs: b.Last,
		})
	}
	for _, g := range w.Gaps {
		out.Gaps = append(out.Gaps, &nodev1.AccessGap{Reason: g.Reason, Lost: g.Lost})
	}
	return out
}

func accessStatsToProto(st access.Stats) *nodev1.AccessStats {
	return &nodev1.AccessStats{
		Queued: st.Queued, LostQueueFull: st.LostQueueFull, LostDisk: st.LostDisk,
		WindowsWritten: st.WindowsWritten, WriteErrors: st.WriteErrors, PendingBuckets: st.PendingBuckets,
	}
}

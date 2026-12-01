package node

import (
	"cmp"
	"slices"
	"time"

	"github.com/google/uuid"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// 分流规则审计命中上报（特性 audit_v1）。
//
// 内核按入站累计「账号命中审计规则」的次数（kernel/audit_hits.go），上报节拍取走并按 (节点, 账号, 审计编号)
// 合并进 pending。一次只有一份在途：收到 AuditAck 才丢；超时或换了新流就原样重发（同一 report_id、同样内容），
// 面板按 (服务器, report_id) 去重。只报编号和次数，不报访问内容。
// 面板没在 Welcome 里声明 audit_v1（旧面板）时取出即丢，免得越积越多；断线期间照常累加，等重连后再发。

const (
	// auditMaxPending 是待报的 (节点, 账号, 审计编号) 条目上限（在途的一份另算）；超了新组合丢弃并计数。
	auditMaxPending = 1 << 16
	// auditMaxHitsPerReport 是一份上报的条目上限，多出来的等这一份确认后再封。
	auditMaxHitsPerReport = 5000
	// auditResendAfter 是在途的一份多久没收到 ack 就重发。
	auditResendAfter = 2 * time.Minute
)

// auditSender 是 Link 的可选扩展：*panel.Session 实现它，测试里的旧假链接不必改。
type auditSender interface {
	SendAuditReport(*nodev1.AuditReport) bool
}

type auditHitKey struct {
	node string
	uid  int64
	id   int64
}

type auditReporter struct {
	// supported 是最近一次 Welcome 是否带 audit_v1；断线不清（断线期间照常累加，重连后再发）。
	supported bool
	pending   map[auditHitKey]uint64
	inflight  *nodev1.AuditReport
	// sentAt 是在途的一份最近一次发出的时刻，零值表示还没在当前流上发过。
	sentAt  time.Time
	dropped uint64
}

// onWelcomeAudit 记下面板是否收审计上报；在途的一份在新流上立刻重发。
func (s *Server) onWelcomeAudit(w *nodev1.Welcome) {
	s.audit.supported = slices.Contains(w.GetFeatures(), panel.FeatureAudit)
	s.audit.sentAt = time.Time{}
	if !s.audit.supported {
		s.audit.pending, s.audit.inflight = nil, nil
	}
}

// collectNodeAudit 取出该入站的审计计数并入待报（上报节拍和删入站前调）。
func (s *Server) collectNodeAudit(n *Node) {
	src, ok := s.kernel.(core.AuditSource)
	if !ok {
		return
	}
	hits := src.TakeAuditHits(n.tag)
	a := s.audit
	if len(hits) == 0 || !a.supported {
		return
	}
	if a.pending == nil {
		a.pending = make(map[auditHitKey]uint64)
	}
	for _, h := range hits {
		k := auditHitKey{node: n.id, uid: h.UserID, id: h.AuditID}
		if _, exists := a.pending[k]; !exists && len(a.pending) >= auditMaxPending {
			a.dropped += h.Hits
			continue
		}
		a.pending[k] += h.Hits
	}
}

// seal 在没有在途的一份时把 pending 封成新的一份（按 节点、账号、编号 排序，至多 auditMaxHitsPerReport 条）。
func (a *auditReporter) seal() {
	if a.inflight != nil || len(a.pending) == 0 {
		return
	}
	keys := make([]auditHitKey, 0, len(a.pending))
	for k := range a.pending {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(x, y auditHitKey) int {
		return cmp.Or(cmp.Compare(x.node, y.node), cmp.Compare(x.uid, y.uid), cmp.Compare(x.id, y.id))
	})
	keys = keys[:min(len(keys), auditMaxHitsPerReport)]
	rep := &nodev1.AuditReport{ReportId: uuid.NewString(), Hits: make([]*nodev1.AuditHit, 0, len(keys))}
	for _, k := range keys {
		rep.Hits = append(rep.Hits, &nodev1.AuditHit{NodeId: k.node, Uid: k.uid, AuditId: k.id, Hits: a.pending[k]})
		delete(a.pending, k)
	}
	a.inflight = rep
	a.sentAt = time.Time{}
}

// reportAudit 在上报节拍里调用：在途的一份到时间就重发，没有就封下一份发出。
func (s *Server) reportAudit() {
	a := s.audit
	if !a.supported || !s.connected || s.link == nil {
		return
	}
	sender, ok := s.link.(auditSender)
	if !ok {
		return
	}
	now := s.clock()
	if a.inflight != nil && !a.sentAt.IsZero() && now.Sub(a.sentAt) < auditResendAfter {
		return
	}
	a.seal()
	if a.inflight == nil {
		return
	}
	if !sender.SendAuditReport(a.inflight) {
		s.log.Debug("审计上报没发出去，留待下个节拍", "report_id", a.inflight.ReportId)
		return
	}
	a.sentAt = now
	if a.dropped > 0 {
		s.log.Warn("审计待报条目超过上限，部分命中次数已丢弃", "次数", a.dropped)
		a.dropped = 0
	}
}

// onAuditAck：面板已入库这一份。丢掉在途的一份，pending 还有就立刻接着发。
func (s *Server) onAuditAck(reportID string) {
	a := s.audit
	if a.inflight == nil || a.inflight.ReportId != reportID {
		s.log.Debug("收到对不上的审计回执，忽略", "report_id", reportID)
		return
	}
	a.inflight, a.sentAt = nil, time.Time{}
	if len(a.pending) > 0 {
		s.reportAudit()
	}
}

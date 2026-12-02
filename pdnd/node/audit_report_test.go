package node

import (
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// auditKernel 在假内核上加审计计数：按 tag 预置命中，取走即清零（与真内核同口径）。
type auditKernel struct {
	*fakeKernel
	mu   sync.Mutex
	hits map[string][]core.AuditHit
}

func (k *auditKernel) TakeAuditHits(tag string) []core.AuditHit {
	k.mu.Lock()
	defer k.mu.Unlock()
	h := k.hits[tag]
	delete(k.hits, tag)
	return h
}

func (k *auditKernel) put(tag string, h ...core.AuditHit) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.hits[tag] = append(k.hits[tag], h...)
}

type auditLink struct {
	*fakeLink
	mu      sync.Mutex
	reports []*nodev1.AuditReport
}

func (l *auditLink) SendAuditReport(m *nodev1.AuditReport) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reports = append(l.reports, proto.Clone(m).(*nodev1.AuditReport))
	return true
}

func (l *auditLink) got() []*nodev1.AuditReport {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*nodev1.AuditReport(nil), l.reports...)
}

func newAuditServer(t *testing.T) (*testServer, *auditKernel, *auditLink, *Node) {
	t.Helper()
	k := &auditKernel{fakeKernel: newFakeKernel(), hits: map[string][]core.AuditHit{}}
	ts := newTestServer(t, k, "")
	al := &auditLink{fakeLink: ts.link}
	ts.Server.link = al
	return ts, k, al, &Node{id: "node-a", tag: "in-a"}
}

func TestAuditHitsDroppedWithoutFeature(t *testing.T) {
	ts, k, al, n := newAuditServer(t)
	welcomeWith(ts)
	k.put("in-a", core.AuditHit{UserID: 7, AuditID: 3, Hits: 2})
	ts.collectNodeAudit(n)
	ts.reportAudit()
	if len(al.got()) != 0 || len(ts.audit.pending) != 0 || len(k.hits) != 0 {
		t.Fatalf("没协商 audit_v1：应取出即丢、不发；发 %d 份，待报 %d", len(al.got()), len(ts.audit.pending))
	}
}

func TestAuditReportMergesWaitsForAckAndResends(t *testing.T) {
	ts, k, al, n := newAuditServer(t)
	welcomeWith(ts, panel.FeatureAudit)
	k.put("in-a", core.AuditHit{UserID: 7, AuditID: 3, Hits: 2}, core.AuditHit{UserID: 5, AuditID: 3, Hits: 1})
	ts.collectNodeAudit(n)
	k.put("in-a", core.AuditHit{UserID: 7, AuditID: 3, Hits: 4})
	ts.collectNodeAudit(n)
	ts.reportAudit()
	got := al.got()
	if len(got) != 1 || len(got[0].Hits) != 2 {
		t.Fatalf("应发 1 份含 2 条：%+v", got)
	}
	h0, h1 := got[0].Hits[0], got[0].Hits[1]
	if h0.NodeId != "node-a" || h0.Uid != 5 || h0.AuditId != 3 || h0.Hits != 1 || h1.Uid != 7 || h1.Hits != 6 {
		t.Fatalf("应按账号排序并合并次数：%+v %+v", h0, h1)
	}
	// 在途期间新命中只进待报，不另发。
	k.put("in-a", core.AuditHit{UserID: 9, AuditID: 1, Hits: 1})
	ts.collectNodeAudit(n)
	ts.reportAudit()
	if len(al.got()) != 1 {
		t.Fatal("没 ack 前不该再发")
	}
	// 超时：原样重发（同一 id、同样内容）。
	ts.clock.advance(auditResendAfter + time.Second)
	ts.reportAudit()
	got = al.got()
	if len(got) != 2 || got[1].ReportId != got[0].ReportId || !proto.Equal(got[0], got[1]) {
		t.Fatalf("超时应原样重发：%d 份", len(got))
	}
	// 对不上的 ack 忽略；对上的 ack 后立刻发待报。
	ts.handleEvent(panel.Event{Kind: panel.EventAuditAck, ReportID: "other"})
	if len(al.got()) != 2 {
		t.Fatal("对不上的 ack 不该触发发送")
	}
	ts.handleEvent(panel.Event{Kind: panel.EventAuditAck, ReportID: got[0].ReportId})
	got = al.got()
	if len(got) != 3 || got[2].ReportId == got[0].ReportId || len(got[2].Hits) != 1 || got[2].Hits[0].Uid != 9 {
		t.Fatalf("ack 后应立刻发下一份：%+v", got)
	}
}

func TestAuditInflightResentOnNewStream(t *testing.T) {
	ts, k, al, n := newAuditServer(t)
	welcomeWith(ts, panel.FeatureAudit)
	k.put("in-a", core.AuditHit{UserID: 7, AuditID: 3, Hits: 1})
	ts.collectNodeAudit(n)
	ts.reportAudit()
	ts.handleEvent(panel.Event{Kind: panel.EventDisconnected})
	// 断线期间照常累加。
	k.put("in-a", core.AuditHit{UserID: 8, AuditID: 3, Hits: 1})
	ts.collectNodeAudit(n)
	welcomeWith(ts, panel.FeatureAudit)
	ts.reportAudit()
	got := al.got()
	if len(got) != 2 || got[1].ReportId != got[0].ReportId || len(ts.audit.pending) != 1 {
		t.Fatalf("新流上应立刻原样重发在途的一份，断线期间的计数留在待报：%d 份，待报 %d", len(got), len(ts.audit.pending))
	}
}

func TestAuditReportSplitsLargeBatches(t *testing.T) {
	ts, k, al, n := newAuditServer(t)
	welcomeWith(ts, panel.FeatureAudit)
	hits := make([]core.AuditHit, auditMaxHitsPerReport+3)
	for i := range hits {
		hits[i] = core.AuditHit{UserID: int64(i + 1), AuditID: 1, Hits: 1}
	}
	k.put("in-a", hits...)
	ts.collectNodeAudit(n)
	ts.reportAudit()
	got := al.got()
	if len(got) != 1 || len(got[0].Hits) != auditMaxHitsPerReport || len(ts.audit.pending) != 3 {
		t.Fatalf("一份至多 %d 条，余下留待报：%d 份，待报 %d", auditMaxHitsPerReport, len(got), len(ts.audit.pending))
	}
}

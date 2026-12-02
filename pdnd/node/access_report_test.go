package node

import (
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/access"
	"github.com/aegispanel/nodeagent/panel"
)

// accessKernel 在假内核上加留证视图：按游标从预置的窗口里取，确认后游标前进（与真记录器同口径）。
type accessKernel struct {
	*fakeKernel
	mu      sync.Mutex
	all     []access.WindowData
	through int64
	acks    []access.Cursor
	reads   int
}

func (k *accessKernel) PendingAccess(max int) (access.Pending, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reads++
	p := access.Pending{Cursor: access.Cursor{Through: k.through}}
	for _, w := range k.all {
		if w.End <= k.through {
			continue
		}
		if len(p.Windows) > 0 && len(w.Buckets)+bucketCount(p.Windows) > max {
			break
		}
		p.Windows = append(p.Windows, w)
		p.Cursor = access.Cursor{Through: w.End, Day: "2026-11-04", Off: w.End}
	}
	return p, nil
}

func bucketCount(ws []access.WindowData) int {
	n := 0
	for _, w := range ws {
		n += len(w.Buckets)
	}
	return n
}

func (k *accessKernel) AckAccess(c access.Cursor) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.acks = append(k.acks, c)
	if c.Through > k.through {
		k.through = c.Through
	}
	return nil
}

func (k *accessKernel) AccessStats() access.Stats { return access.Stats{Queued: 7, LostQueueFull: 1} }

type accessLink struct {
	*fakeLink
	mu      sync.Mutex
	reject  bool
	reports []*nodev1.AccessReport
}

func (l *accessLink) SendAccessReport(m *nodev1.AccessReport) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reject {
		return false
	}
	l.reports = append(l.reports, proto.Clone(m).(*nodev1.AccessReport))
	return true
}

func (l *accessLink) got() []*nodev1.AccessReport {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*nodev1.AccessReport(nil), l.reports...)
}

func newAccessServer(t *testing.T, wins ...access.WindowData) (*testServer, *accessKernel, *accessLink) {
	t.Helper()
	k := &accessKernel{fakeKernel: newFakeKernel(), all: wins}
	ts := newTestServer(t, k, "")
	al := &accessLink{fakeLink: ts.link}
	ts.Server.link = al
	return ts, k, al
}

func accessWin(end int64, hosts ...string) access.WindowData {
	w := access.WindowData{Start: end - 300_000, End: end}
	for _, h := range hosts {
		w.Buckets = append(w.Buckets, access.Record{Kind: "b", UID: 42, Src: "203.0.113.9", In: "in-1", Dst: h, Port: 443, Net: "tcp", Conns: 3, Fail: 1, First: end - 200_000, Last: end - 100_000})
	}
	return w
}

func TestAccessReportNotSentWithoutFeature(t *testing.T) {
	ts, k, al := newAccessServer(t, accessWin(1000, "a.test"))
	welcomeWith(ts)
	ts.report()
	if k.reads != 0 || len(al.got()) != 0 {
		t.Fatalf("没协商 access_v1 不该读或发：读 %d 次，发 %d 份", k.reads, len(al.got()))
	}
}

func TestAccessReportCarriesEverythingAndWaitsForAck(t *testing.T) {
	ts, k, al := newAccessServer(t, accessWin(1000, "a.test", "b.test"), accessWin(2000, "c.test"))
	welcomeWith(ts, panel.FeatureAccess)
	ts.report()
	got := al.got()
	if len(got) != 1 || len(got[0].Windows) != 2 {
		t.Fatalf("应发 1 份含 2 个窗口：%+v", got)
	}
	w := got[0].Windows[0]
	b := w.Buckets[0]
	if w.EndUnixMs != 1000 || len(w.Buckets) != 2 || b.Uid != 42 || b.Src != "203.0.113.9" || b.Inbound != "in-1" || b.Dst != "a.test" ||
		b.Port != 443 || b.Network != "tcp" || b.Conns != 3 || b.Fail != 1 || b.FirstUnixMs == 0 || b.LastUnixMs == 0 {
		t.Fatalf("窗口内容不对：%+v", w)
	}
	if got[0].Stats.GetQueued() != 7 || got[0].Stats.GetLostQueueFull() != 1 {
		t.Fatalf("stats 没带上：%+v", got[0].Stats)
	}
	// 在途期间不重复发，也不推进游标。
	ts.report()
	if len(al.got()) != 1 || len(k.acks) != 0 {
		t.Fatalf("没 ack 前不该再发或推进游标：发 %d 份，ack %d 次", len(al.got()), len(k.acks))
	}
	// 超时没 ack：按同一游标重发同样的窗口。
	ts.clock.advance(accessResendAfter + time.Second)
	ts.report()
	got = al.got()
	if len(got) != 2 || len(got[1].Windows) != 2 || got[1].ReportId == got[0].ReportId {
		t.Fatalf("超时应重发同样的窗口（新 id）：%d 份", len(got))
	}
	// 迟到的旧 id ack 不算数。
	ts.handleEvent(panel.Event{Kind: panel.EventAccessAck, ReportID: got[0].ReportId})
	if len(k.acks) != 0 {
		t.Fatal("旧 report_id 的 ack 不该推进游标")
	}
	ts.handleEvent(panel.Event{Kind: panel.EventAccessAck, ReportID: got[1].ReportId})
	if len(k.acks) != 1 || k.acks[0].Through != 2000 {
		t.Fatalf("ack 应推进游标到 2000：%+v", k.acks)
	}
}

func TestAccessAckSendsNextBatchImmediately(t *testing.T) {
	ts, k, al := newAccessServer(t, accessWin(1000, "a.test"), accessWin(2000, "b.test"))
	k.fakeKernel = newFakeKernel()
	welcomeWith(ts, panel.FeatureAccess)
	// 让一份只装得下一个窗口：把第二个窗口做大。
	k.all[1] = accessWin(2000, make([]string, accessMaxBuckets)...)
	ts.report()
	first := al.got()
	if len(first) != 1 || len(first[0].Windows) != 1 {
		t.Fatalf("第一份应只装第一个窗口：%+v", first)
	}
	ts.handleEvent(panel.Event{Kind: panel.EventAccessAck, ReportID: first[0].ReportId})
	all := al.got()
	if len(all) != 2 || all[1].Windows[0].EndUnixMs != 2000 {
		t.Fatalf("ack 后应立刻发下一份：%d 份", len(all))
	}
}

func TestAccessInflightIsDroppedOnDisconnect(t *testing.T) {
	ts, k, al := newAccessServer(t, accessWin(1000, "a.test"))
	welcomeWith(ts, panel.FeatureAccess)
	ts.report()
	ts.handleEvent(panel.Event{Kind: panel.EventDisconnected})
	welcomeWith(ts, panel.FeatureAccess)
	ts.report()
	if got := al.got(); len(got) != 2 || len(k.acks) != 0 {
		t.Fatalf("重连后应按游标重发：发 %d 份，ack %d 次", len(got), len(k.acks))
	}
}

func TestAccessIdleReportIsStatsOnlyAndRateLimited(t *testing.T) {
	ts, _, al := newAccessServer(t)
	welcomeWith(ts, panel.FeatureAccess)
	ts.report()
	got := al.got()
	if len(got) != 1 || len(got[0].Windows) != 0 || got[0].Stats == nil {
		t.Fatalf("没有窗口时应发一份只带 stats 的报告：%+v", got)
	}
	ts.handleEvent(panel.Event{Kind: panel.EventAccessAck, ReportID: got[0].ReportId})
	ts.report()
	if len(al.got()) != 1 {
		t.Fatal("5 分钟内不该再发空报告")
	}
	ts.clock.advance(accessIdleReportEvery + time.Second)
	ts.report()
	if len(al.got()) != 2 {
		t.Fatal("过了 5 分钟应再发一份")
	}
}

func TestAccessSendFailureKeepsNothingInflight(t *testing.T) {
	ts, k, al := newAccessServer(t, accessWin(1000, "a.test"))
	welcomeWith(ts, panel.FeatureAccess)
	al.mu.Lock()
	al.reject = true
	al.mu.Unlock()
	ts.report()
	al.mu.Lock()
	al.reject = false
	al.mu.Unlock()
	ts.report()
	if len(al.got()) != 1 || len(k.acks) != 0 {
		t.Fatalf("发送失败的下一拍应重新发出：发 %d 份", len(al.got()))
	}
}

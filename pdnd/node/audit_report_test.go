package node

import (
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

// 审计命中上报的用例：真 NativeCore、真 socks 入站、真分流 Runtime 计数，假会话收上报、发回执。

const (
	auditUserA = "6f1e0c1a-2b3d-4c5e-8f70-0000000000a1"
	auditUserB = "6f1e0c1a-2b3d-4c5e-8f70-0000000000a2"
)

type auditLink struct {
	*fakeLink
	mu      sync.Mutex
	reports []*nodev1.AuditReport
}

func (l *auditLink) SendAuditReport(m *nodev1.AuditReport) bool {
	return l.record(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.reports = append(l.reports, proto.Clone(m).(*nodev1.AuditReport))
	})
}

func (l *auditLink) got() []*nodev1.AuditReport {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*nodev1.AuditReport(nil), l.reports...)
}

// auditDoc 是带审计规则的 socks 节点配置：plain.localhost 先命中一条不审计的拦截规则，其余 localhost 命中审计编号 7。
func auditDoc(t *testing.T, port int, audit any) *nodev1.NodeConfig {
	t.Helper()
	return nodeConfig(t, "audit-node", "socks", map[string]any{
		"server_port": port,
		"routes": []any{
			map[string]any{"matcher": map[string]any{"domain": []any{"plain.localhost"}}, "outbound": "block"},
			map[string]any{"matcher": map[string]any{"domain_suffix": []any{"localhost"}}, "outbound": "block", "audit": audit},
		},
		"final": "direct",
	})
}

// newAuditKernelServer 起真内核与一个带审计规则的 socks 节点（账号 1 = auditUserA，2 = auditUserB）。
func newAuditKernelServer(t *testing.T, features ...string) (*testServer, *auditLink, int, *net.TCPAddr) {
	t.Helper()
	allowLoopbackTargets(t)
	echo := startEchoServer(t)
	ts := newTestServer(t, newNativeKernel(t), "")
	al := &auditLink{fakeLink: ts.link}
	ts.Server.link = al
	welcomeWith(ts, features...)
	port := freeTCPPort(t)
	ts.config(auditDoc(t, port, 7))
	ts.usersFull("audit-node", "v1", auditUserA, auditUserB)
	if n := ts.node(t, "audit-node"); !n.started || n.failed != nil {
		t.Fatalf("应装上：started=%v failed=%+v", n.started, n.failed)
	}
	return ts, al, port, echo
}

// hitAudits 按固定顺序连几次：A 两次、B 一次命中审计规则；A 连 plain.localhost（首条命中的规则不审计）、连回声 IP（走 final）。
func hitAudits(t *testing.T, port int, echo *net.TCPAddr) {
	t.Helper()
	for _, c := range []struct{ user, host string }{{auditUserA, "localhost"}, {auditUserA, "a.localhost"}, {auditUserB, "localhost"}, {auditUserA, "plain.localhost"}} {
		if tunnelWorks(dialSOCKSDomain(t, port, c.user, c.host, echo.Port)) {
			t.Fatalf("%s 应被拦", c.host)
		}
	}
	if !tunnelWorks(dialSOCKSTunnel(t, port, auditUserA, echo)) {
		t.Fatal("回声 IP 应直连")
	}
}

func hitsOf(r *nodev1.AuditReport) map[[2]int64]uint64 {
	out := map[[2]int64]uint64{}
	for _, h := range r.GetHits() {
		if h.GetNodeId() != "audit-node" {
			continue
		}
		out[[2]int64{h.GetUid(), h.GetAuditId()}] += h.GetHits()
	}
	return out
}

// 面板声明 audit_v1：上报节拍发一份（只有编号与次数），没回执前不另发，超时与换流原样重发，回执对上才丢、接着发新的一份。
func TestAuditHitsReportedThroughRealKernel(t *testing.T) {
	ts, al, port, echo := newAuditKernelServer(t, panel.FeatureAudit)
	hitAudits(t, port, echo)
	ts.report()
	got := al.got()
	if len(got) != 1 {
		t.Fatalf("应发 1 份，发了 %d 份", len(got))
	}
	want := map[[2]int64]uint64{{1, 7}: 2, {2, 7}: 1}
	if h := hitsOf(got[0]); len(h) != len(want) || h[[2]int64{1, 7}] != 2 || h[[2]int64{2, 7}] != 1 || len(got[0].Hits) != 2 {
		t.Fatalf("命中次数不对：%+v，应为 %v", got[0].Hits, want)
	}
	first := got[0].ReportId

	// 在途期间的新命中只进待报，不另发。
	hitAudits(t, port, echo)
	ts.report()
	if len(al.got()) != 1 {
		t.Fatal("没回执前不该再发")
	}
	// 超时原样重发（同一 report_id、同样内容）。
	ts.clock.advance(2*time.Minute + time.Second) // 写死 2 分钟：面板与说明按这个数写
	ts.report()
	if got = al.got(); len(got) != 2 || !proto.Equal(got[0], got[1]) {
		t.Fatalf("超时应原样重发：%d 份", len(got))
	}
	// 换流：在途的一份在新流上立刻重发。
	ts.disconnect()
	welcomeWith(ts, panel.FeatureAudit)
	ts.report()
	if got = al.got(); len(got) != 3 || got[2].ReportId != first {
		t.Fatalf("换流后应原样重发在途的一份：%d 份", len(got))
	}
	// 对不上的回执忽略；对上的回执丢掉在途的一份，立刻发待报的下一份。
	ts.handleEvent(panel.Event{Kind: panel.EventAuditAck, ReportID: "other"})
	if len(al.got()) != 3 {
		t.Fatal("对不上的回执不该触发发送")
	}
	ts.handleEvent(panel.Event{Kind: panel.EventAuditAck, ReportID: first})
	got = al.got()
	if len(got) != 4 || got[3].ReportId == first {
		t.Fatalf("回执后应立刻发下一份：%d 份", len(got))
	}
	if h := hitsOf(got[3]); h[[2]int64{1, 7}] != 2 || h[[2]int64{2, 7}] != 1 {
		t.Fatalf("第二轮命中次数不对：%+v", got[3].Hits)
	}
	ts.handleEvent(panel.Event{Kind: panel.EventAuditAck, ReportID: got[3].ReportId})
	ts.clock.advance(2*time.Minute + time.Second) // 写死 2 分钟：面板与说明按这个数写
	ts.report()
	if len(al.got()) != 4 {
		t.Fatal("全部确认、没有新命中时不该再发")
	}
}

// 面板没声明 audit_v1（旧面板）：计数取出即丢，不发，也不越积越多；之后换成新面板只报换流以后的命中。
func TestAuditHitsDroppedWithoutPanelFeature(t *testing.T) {
	ts, al, port, echo := newAuditKernelServer(t)
	hitAudits(t, port, echo)
	ts.report()
	if len(al.got()) != 0 || len(ts.audit.pending) != 0 || ts.audit.inflight != nil {
		t.Fatalf("旧面板不该收到审计上报：发 %d 份，待报 %d", len(al.got()), len(ts.audit.pending))
	}
	if left := ts.kernel.(core.AuditSource).TakeAuditHits(ts.node(t, "audit-node").tag); left != nil {
		t.Fatalf("内核里的计数应已取走：%+v", left)
	}
	ts.disconnect()
	welcomeWith(ts, panel.FeatureAudit)
	ts.report()
	if len(al.got()) != 0 {
		t.Fatal("换成新面板后，之前的命中不该补报")
	}
}

// 删节点前收最后一轮：配置里拿掉节点时，内核里还没取的计数进待报，下一个节拍照常发出。
func TestAuditHitsCollectedBeforeNodeRemoved(t *testing.T) {
	ts, al, port, echo := newAuditKernelServer(t, panel.FeatureAudit)
	hitAudits(t, port, echo)
	ts.config()
	ts.report()
	got := al.got()
	if len(got) != 1 || hitsOf(got[0])[[2]int64{1, 7}] != 2 {
		t.Fatalf("删节点前的命中应照常上报：%+v", got)
	}
}

// 审计编号必须是正整数：0、负数、非数字整份配置拒收，旧配置照常服务。
func TestAuditIDMustBePositive(t *testing.T) {
	for _, bad := range []any{0, -3, "x"} {
		ts, _, port, _ := newAuditKernelServer(t, panel.FeatureAudit)
		ts.config(auditDoc(t, port, bad))
		n := ts.node(t, "audit-node")
		if n.failed == nil || !n.started {
			t.Fatalf("audit=%v 应拒收、旧配置照常服务：started=%v failed=%+v", bad, n.started, n.failed)
		}
	}
}

// 一份上报至多 5000 条，余下留待回执后再发。写死数字不引常量：面板一份只收 10000 条（access MaxAuditHits），
// 常量被改大时这里要红。
func TestAuditReportSplitsLargeBatches(t *testing.T) {
	const limit = 5000
	a := &auditReporter{supported: true, pending: map[auditHitKey]uint64{}}
	for i := range limit + 3 {
		a.pending[auditHitKey{node: "n", uid: int64(i + 1), id: 1}] = 1
	}
	a.seal()
	if a.inflight == nil || len(a.inflight.Hits) != limit || len(a.pending) != 3 {
		t.Fatalf("一份至多 %d 条：在途 %v，待报 %d", limit, a.inflight != nil, len(a.pending))
	}
	if a.inflight.Hits[0].Uid != 1 || a.inflight.Hits[limit-1].Uid != limit {
		t.Fatal("应按账号顺序封前面的条目")
	}
}

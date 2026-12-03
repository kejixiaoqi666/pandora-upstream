package panel

import (
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

// 审计命中上报原样发给面板；面板的 AuditAck 原样交给编排层（EventAuditAck 带 report_id）。
func TestSessionAuditReportAndAck(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	s, _, _ := newSessionFixture(t, pki, id, fc, nil)
	st := fc.takeStream(t, 5*time.Second)
	if err := st.SendWelcome(60, 30); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, s, EventWelcome)
	rep := &nodev1.AuditReport{ReportId: "r1", Hits: []*nodev1.AuditHit{{NodeId: "n1", Uid: 7, AuditId: 2, Hits: 9}}}
	if !s.SendAuditReport(rep) {
		t.Fatal("SendAuditReport")
	}
	for {
		m, err := st.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if got := m.GetAuditReport(); got != nil {
			if !proto.Equal(got, rep) {
				t.Fatalf("面板收到的上报与发出的不一致：%v", got)
			}
			break
		}
	}
	if err := st.Send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_AuditAck{AuditAck: &nodev1.AuditAck{ReportId: "r1"}}}); err != nil {
		t.Fatal(err)
	}
	if ev := nextEvent(t, s, EventAuditAck); ev.ReportID != "r1" {
		t.Fatalf("EventAuditAck 的 report_id = %q", ev.ReportID)
	}
	st.end()
}

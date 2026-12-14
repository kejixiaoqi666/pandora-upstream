package node

import (
	"github.com/aegispanel/nodeagent/internal/meter"
	"google.golang.org/protobuf/proto"
	"testing"
)

func TestMeterRestartHalfConfirmed(t *testing.T) {
	dir := t.TempDir()
	w := meter.New(dir)
	a, err := w.Counter(meter.Key{Node: "a", ID: 1})
	must(t, err)
	b, err := w.Counter(meter.Key{Node: "b", ID: 1, Group: "g", Code: 2})
	must(t, err)
	a.Up.Add(13)
	b.Down.Add(17)
	first := drainServer(t, dir)
	first.welcome()
	original := first.link.trafficReports()[0]
	must(t, meter.Confirm(dir, []meter.Mark{first.drain.rows[0].Mark}))
	a.Down.Add(11)
	b.Up.Add(19)
	next := drainServer(t, dir)
	next.welcome()
	if !proto.Equal(next.link.trafficReports()[0], original) {
		t.Fatal("重启改变了未确认的报告")
	}
	next.onTrafficAck(original.ReportId)
	next.report()
	reports := next.link.trafficReports()
	if len(reports) != 2 || reports[1].ReportId == original.ReportId {
		t.Fatal(reports)
	}
	assertStrings(t, "新增流量", chainEntriesOf(reports[1]), "a/1#:0:0/11", "b/1#g:2:19/0")
	next.onTrafficAck(reports[1].ReportId)
	last := drainServer(t, dir)
	last.welcome()
	if len(last.link.trafficReports()) != 0 {
		t.Fatal("重复扣量")
	}
}

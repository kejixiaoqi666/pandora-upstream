package node

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
)

func drainServer(t *testing.T, dir string) *testServer {
	t.Helper()
	ts := newTestServer(t, newFakeKernel(), "")
	must(t, ts.SetDrainDir(dir))
	ts.clock.t = time.Now()
	return ts
}

func TestDrainRestart(t *testing.T) {
	dir := t.TempDir()
	parent := drainServer(t, dir)
	parent.welcome()
	must(t, PersistDrain(dir, map[string][]core.UserTraffic{"n1": {trafficOf(1, 10, 20), trafficOf(1, 3, -1), {ID: 1, ChainGroup: "g", ChainCode: 2, Upload: 4}}}))
	parent.clock.t = time.Now()
	parent.link.down = true
	parent.report()
	parent.link.down = false
	parent.report()
	first := parent.link.trafficReports()[0]
	must(t, uuid.Validate(first.ReportId))
	assertStrings(t, "尾流量", chainEntriesOf(first), "n1/1#:0:13/20", "n1/1#g:2:4/0")
	parent.disconnect()
	parent.FlushDrain()
	parent.welcome()
	if got := parent.link.trafficReports(); len(got) != 2 || !proto.Equal(first, got[1]) {
		t.Fatalf("重连报告 %v", got)
	}
	parent.onTrafficAck("无关")
	child := drainServer(t, dir)
	child.welcome()
	reports := child.link.trafficReports()
	if len(reports) != 1 || !proto.Equal(first, reports[0]) {
		t.Fatalf("重启未重发 %s：%v", first.ReportId, reports)
	}
	child.handleEvent(panel.Event{Kind: panel.EventTrafficAck, ReportID: first.ReportId})
	next := drainServer(t, dir)
	next.welcome()
	if len(next.link.trafficReports()) != 0 {
		t.Fatal("已确认的尾流量重发了")
	}
}

func TestDrainPublishAllOrNone(t *testing.T) {
	dir := t.TempDir()
	rows := make([]core.UserTraffic, maxTrafficEntriesPerReport)
	for i := range rows {
		rows[i] = trafficOf(int64(i+1), 1, 0)
	}
	// 第二份序列化失败时，第一份已经写入临时目录，不得对消费者可见。
	traffic := map[string][]core.UserTraffic{"a": rows, "z\xff": {trafficOf(1, 1, 1)}}
	if PersistDrain(dir, traffic) == nil {
		t.Fatal("非法 UTF-8 应导致封存失败")
	}
	files, err := os.ReadDir(dir)
	must(t, err)
	if len(files) != 0 {
		t.Fatal("部分发布", files)
	}
	traffic["z"] = traffic["z\xff"]
	delete(traffic, "z\xff")
	must(t, PersistDrain(dir, traffic))
	ts := drainServer(t, dir)
	ts.welcome()
	first := ts.link.trafficReports()[0]
	if len(first.Entries) != len(rows) {
		t.Fatal("首份条数错误")
	}
	ts.onTrafficAck(first.ReportId)
	second := ts.link.trafficReports()[1]
	assertStrings(t, "第二份", entriesOf(second), "z/1:1/1")
	next := drainServer(t, dir)
	next.welcome()
	if second.ReportId == first.ReportId || !proto.Equal(second, next.link.trafficReports()[0]) {
		t.Fatal("第二份没有独立固定 ID")
	}
	next.onTrafficAck(second.ReportId)
	if len(next.link.trafficReports()) != 1 {
		t.Fatal("重试多出一份")
	}
}

func TestDrainExpiry(t *testing.T) {
	for _, restart := range []bool{false, true} {
		dir := t.TempDir()
		must(t, PersistDrain(dir, map[string][]core.UserTraffic{"n": {trafficOf(1, 3, 4)}}))
		ts := drainServer(t, dir)
		ts.welcome()
		if len(ts.link.trafficReports()) != 1 {
			t.Fatal("首次未发")
		}
		if restart {
			ts = drainServer(t, dir)
			ts.clock.jumpWall(48 * time.Hour)
			ts.welcome()
			if len(ts.link.trafficReports()) != 0 {
				t.Fatal("重启重置了封存时间")
			}
		} else {
			ts.clock.m += 48 * time.Hour
			ts.report()
			if len(ts.link.trafficReports()) != 1 {
				t.Fatal("超过单调钟时限仍重发")
			}
		}
		if ts.traffic.droppedBytes != 7 || ts.traffic.droppedReports != 1 {
			t.Fatal("没有统计过期丢弃")
		}
	}
}

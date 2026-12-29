package node

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/panel"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

func TestPersistReportValidationAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	rid := uuid.NewString()
	entries := []*nodev1.TrafficEntry{{NodeId: "n1", Uid: 7, Upload: 12, Download: 34}}
	now := time.Now()
	if err := PersistReport(dir, "not-a-uuid", now, entries); err == nil {
		t.Fatal("expected invalid uuid error")
	}
	tooMany := make([]*nodev1.TrafficEntry, maxTrafficEntriesPerReport+1)
	if err := PersistReport(dir, rid, now, tooMany); err == nil {
		t.Fatal("expected oversized batch error")
	}
	if err := PersistReport(dir, rid, now, entries); err != nil {
		t.Fatal(err)
	}
	ts := drainServer(t, dir)
	ts.welcome()
	reports := ts.link.trafficReports()
	if len(reports) != 1 || reports[0].ReportId != rid || reports[0].Entries[0].Upload != 12 || reports[0].Entries[0].Download != 34 {
		t.Fatalf("unexpected replayed report: %#v", reports)
	}
}

func TestShutdownDisconnectPersistsInflightAndPendingWithoutLossOrDup(t *testing.T) {
	dir := t.TempDir()
	ts := drainServer(t, dir)
	ts.welcome()
	ts.bufferTraffic("n1", []core.UserTraffic{{ID: 1, Upload: 100, Download: 200}})
	ts.flushTraffic()
	first := ts.link.trafficReports()[0]
	inflightID := first.ReportId
	// 再追加一条留在 pending 中。
	ts.bufferTraffic("n2", []core.UserTraffic{{ID: 2, Upload: 30, Download: 40}})

	// 模拟断链且关停 ctx 已超时：必须将 inflight（保留原 report_id）和 pending 全部落盘并清空内存缓冲。
	ts.link.down = true
	ts.connected = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ts.Shutdown(ctx, nil, true)

	if !ts.traffic.empty() {
		t.Fatalf("expected memory traffic buffer cleared after persisting, bytes=%d", ts.traffic.bytes())
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 2 {
		t.Fatalf("expected 2 persisted drain batches (inflight + pending), got %d", len(entries))
	}

	// 重启后逐批续报：inflight 必须保留原始 report_id，pending 亦完整送达且不丢不重。
	restarted := drainServer(t, dir)
	restarted.welcome()
	gotIDs := make(map[string]bool)
	gotNodes := make(map[string]uint64)
	for len(gotNodes) < 2 {
		reps := restarted.link.trafficReports()
		if len(reps) == 0 {
			t.Fatal("expected replayed report after restart")
		}
		last := reps[len(reps)-1]
		gotIDs[last.ReportId] = true
		for _, e := range last.Entries {
			gotNodes[e.NodeId] += e.Upload + e.Download
		}
		restarted.onTrafficAck(last.ReportId)
	}
	if !gotIDs[inflightID] {
		t.Fatalf("inflight report_id %s was not preserved across shutdown restart: got=%v", inflightID, gotIDs)
	}
	if gotNodes["n1"] != 300 || gotNodes["n2"] != 70 {
		t.Fatalf("unexpected total replayed bytes: %#v", gotNodes)
	}
	// 确认全部落盘批次后再次重启不得重复发送。
	final := drainServer(t, dir)
	final.clock.t = time.Now()
	final.welcome()
	if got := final.link.trafficReports(); len(got) != 0 {
		t.Fatalf("expected no duplicate reports after acks, got %d", len(got))
	}
}

func TestShutdownPreservesSealedWallAndDropsExpiredAfterRestart(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Round(0)
	ts := drainServer(t, dir)
	ts.clock.t = base
	ts.welcome()
	ts.bufferTraffic("n1", []core.UserTraffic{{ID: 1, Upload: 500, Download: 600}})
	ts.flushTraffic()
	if ts.traffic.inflight == nil {
		t.Fatal("expected inflight report")
	}

	// 推进 47h 后断链关停：落盘批次时间戳必须保留原始 base（而非关停时刻）。
	ts.clock.t = base.Add(47 * time.Hour)
	ts.link.down = true
	ts.connected = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ts.Shutdown(ctx, nil, true)

	// 再过 30h（距原始封存 77h >= 48h maxInflightAge）重启：必须安全丢弃不重发。
	restarted := drainServer(t, dir)
	restarted.clock.t = base.Add(77 * time.Hour)
	restarted.welcome()
	if got := restarted.link.trafficReports(); len(got) != 0 {
		t.Fatalf("expected expired persisted inflight dropped, got %d reports", len(got))
	}
	if restarted.traffic.droppedReports != 1 || restarted.traffic.droppedBytes != 1100 {
		t.Fatalf("unexpected drop counters: reports=%d bytes=%d", restarted.traffic.droppedReports, restarted.traffic.droppedBytes)
	}
}

func TestShutdownFullBufferDoesNotDropInflightOrDrainedTail(t *testing.T) {
	dir := t.TempDir()
	ts := drainServer(t, dir)
	ts.welcome()
	ts.bufferTraffic("n-inflight", []core.UserTraffic{{ID: 1, Upload: 100, Download: 200}})
	ts.flushTraffic()
	inflightID := ts.traffic.inflight.id

	// 塞满长期缓冲上限 maxBufferedTrafficUsers（包含 inflight 的 1 条）。
	ts.traffic.pending = make(map[trafficKey]*nodev1.TrafficEntry, maxBufferedTrafficUsers-1)
	for i := 1; i < maxBufferedTrafficUsers; i++ {
		k := trafficKey{node: "n-fill", uid: int64(i + 1)}
		ts.traffic.pending[k] = &nodev1.TrafficEntry{NodeId: "n-fill", Uid: int64(i + 1), Upload: 1}
	}
	if ts.traffic.size() != maxBufferedTrafficUsers {
		t.Fatalf("expected buffer full at %d, got %d", maxBufferedTrafficUsers, ts.traffic.size())
	}

	ts.link.down = true
	ts.connected = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ts.Shutdown(ctx, map[string][]core.UserTraffic{
		"n-tail": {{ID: 999999, Upload: 77, Download: 88}},
	}, true)

	if ts.traffic.droppedReports != 0 || ts.traffic.droppedBytes != 0 {
		t.Fatalf("shutdown tail traffic dropped inflight or pending: reports=%d bytes=%d", ts.traffic.droppedReports, ts.traffic.droppedBytes)
	}
	if !ts.traffic.empty() {
		t.Fatalf("expected memory buffer empty after persist, size=%d", ts.traffic.size())
	}

	// 验证落盘后 inflight 原 report_id 与新尾流量都在，且无人丢失（遍历全部 5000 条分片）。
	restarted := drainServer(t, dir)
	restarted.welcome()
	gotIDs := make(map[string]bool)
	gotTail := uint64(0)
	gotInflight := uint64(0)
	seen := 0
	for {
		reps := restarted.link.trafficReports()
		if seen >= len(reps) {
			break
		}
		last := reps[seen]
		seen++
		if !gotIDs[last.ReportId] {
			gotIDs[last.ReportId] = true
			for _, e := range last.Entries {
				switch e.NodeId {
				case "n-inflight":
					gotInflight += e.Upload + e.Download
				case "n-tail":
					gotTail += e.Upload + e.Download
				}
			}
		}
		restarted.handleEvent(panel.Event{Kind: panel.EventTrafficAck, ReportID: last.ReportId})
	}
	if !gotIDs[inflightID] || gotInflight != 300 || gotTail != 165 {
		t.Fatalf("lost data across full-buffer shutdown: seen=%d gotInflightID=%v inflight=%d tail=%d", seen, gotIDs[inflightID], gotInflight, gotTail)
	}
}

package wire

import (
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

func TestAccessFromProtoKeepsEveryFieldAndFlagsBadSources(t *testing.T) {
	in := &nodev1.AccessReport{
		ReportId: "r1",
		Stats:    &nodev1.AccessStats{Queued: 5, LostQueueFull: 2, PendingBuckets: 3},
		Windows: []*nodev1.AccessWindow{{
			StartUnixMs: 1_000, EndUnixMs: 301_000,
			Gaps: []*nodev1.AccessGap{{Reason: "queue_full", Lost: 4}},
			Buckets: []*nodev1.AccessBucket{
				{Uid: 7, Src: " 203.0.113.9 ", Inbound: "in-1", Dst: "a.test", Port: 443, Network: "tcp", Conns: 3, Fail: 1, FirstUnixMs: 2_000, LastUnixMs: 3_000},
				{Uid: 7, Src: "not-an-ip", Dst: "b.test", Port: 80, Network: "udp", Conns: 1},
			},
		}},
	}
	out := AccessFromProto(in)
	if len(out.Windows) != 1 || out.Stats == nil || out.Stats.Queued != 5 || out.Stats.PendingBuckets != 3 {
		t.Fatalf("窗口或统计丢了：%+v", out)
	}
	w := out.Windows[0]
	if w.Start.UnixMilli() != 1_000 || w.End.UnixMilli() != 301_000 || len(w.Gaps) != 1 || w.Gaps[0].Lost != 4 || len(w.Buckets) != 2 {
		t.Fatalf("窗口内容不对：%+v", w)
	}
	b := w.Buckets[0]
	if b.NodeUID != 7 || b.Src.String() != "203.0.113.9" || b.Inbound != "in-1" || b.Dst != "a.test" || b.Port != 443 ||
		b.Network != "tcp" || b.Conns != 3 || b.Fail != 1 || b.First.UnixMilli() != 2_000 || b.Last.UnixMilli() != 3_000 {
		t.Fatalf("桶内容不对：%+v", b)
	}
	if w.Buckets[1].Src.IsValid() {
		t.Fatal("解析不了的来源应带零值地址过去，由入账端计为不合规桶，不能在这里静默丢掉")
	}
}

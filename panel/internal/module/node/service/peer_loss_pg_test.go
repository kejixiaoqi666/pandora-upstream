package service

import (
	"testing"
	"time"
)

// 心跳带来的网段重传：同一小时的两拍相加（连接数取峰值），读出来按重传降序，非法前缀不入库，
// 清理只删过期小时。
func TestPeerLossHeartbeatRoundTripPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	at := e.svc.now()
	beat := func(pl []PeerLoss, when time.Time) {
		t.Helper()
		m := HostMetrics{PeerLoss: pl}
		if err := e.svc.RecordHeartbeat(ctx, f.server, nil, &m, when); err != nil {
			t.Fatal(err)
		}
	}
	beat([]PeerLoss{
		{Prefix: "1.1.0.0/16", Conns: 2, SegsOut: 100, SegsRetrans: 20, BytesSent: 1000, BytesRetrans: 200},
		{Prefix: "bad", SegsOut: 5},
		{Prefix: "", Conns: 9, SegsOut: 900, SegsRetrans: 1},
	}, at)
	beat([]PeerLoss{{Prefix: "1.1.0.0/16", Conns: 4, SegsOut: 100, SegsRetrans: 10}}, at.Add(30*time.Second))

	rep, err := e.svc.ServerPeerLoss(ctx, f.server, 1)
	if err != nil {
		t.Fatal(err)
	}
	if rep.TotalSegsOut != 1100 || rep.TotalSegsRetrans != 31 {
		t.Fatalf("整机合计不对：%+v", rep)
	}
	if len(rep.Peers) != 1 || rep.Peers[0].Prefix != "1.1.0.0/16" || rep.Peers[0].SegsOut != 200 ||
		rep.Peers[0].SegsRetrans != 30 || rep.Peers[0].Conns != 4 {
		t.Fatalf("同一小时两拍应相加、连接数取峰值：%+v", rep.Peers)
	}

	// 清理：窗口外的小时被删，当前小时的留着
	old := at.Add(-PeerLossRetention - 2*time.Hour)
	beat([]PeerLoss{{Prefix: "9.9.0.0/16", Conns: 1, SegsOut: 10, SegsRetrans: 1}}, old)
	n, err := e.svc.repo.TrimPeerLoss(ctx, at.Add(-PeerLossRetention))
	if err != nil || n != 1 {
		t.Fatalf("应只删 1 行过期汇总：n=%d err=%v", n, err)
	}
	if rep, err = e.svc.ServerPeerLoss(ctx, f.server, 48); err != nil || rep.TotalSegsRetrans != 31 {
		t.Fatalf("清理后当前小时应还在：%+v err=%v", rep, err)
	}
}

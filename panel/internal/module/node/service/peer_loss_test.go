package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

func TestValidPeerPrefix(t *testing.T) {
	ok := []string{"", "203.0.0.0/16", "2001:db8::/32"}
	bad := []string{"203.0.113.9", "203.0.113.0/24", "203.1.0.0/16x", "203.0.5.0/16", "2001:db8::/48", "::ffff:203.0.0.0/112", "not-a-prefix"}
	for _, s := range ok {
		if !validPeerPrefix(s) {
			t.Fatalf("%q 应合法", s)
		}
	}
	for _, s := range bad {
		if validPeerPrefix(s) {
			t.Fatalf("%q 应拒绝", s)
		}
	}
}

func TestPeerLossRowsSanitizes(t *testing.T) {
	in := []PeerLoss{
		{Prefix: "203.0.0.0/16", Conns: 3, SegsOut: 100, SegsRetrans: 10},
		{Prefix: "203.0.0.0/16", Conns: 5, SegsOut: 50, SegsRetrans: 5}, // 同一网段合并，连接数取大
		{Prefix: "evil", SegsOut: 1},                                    // 非法前缀丢弃
		{Prefix: "", Conns: 2, SegsOut: 1 << 63, SegsRetrans: 1 << 63},  // 超出 int64 的封顶
	}
	got := peerLossRows(in)
	if len(got) != 2 {
		t.Fatalf("应剩 2 行：%+v", got)
	}
	if got[0].Prefix != "203.0.0.0/16" || got[0].Conns != 5 || got[0].SegsOut != 150 || got[0].SegsRetrans != 15 {
		t.Fatalf("合并不对：%+v", got[0])
	}
	if got[1].SegsOut != 1<<63-1 || got[1].SegsRetrans != 1<<63-1 {
		t.Fatalf("应封顶到 int64 上限：%+v", got[1])
	}
	long := make([]PeerLoss, 30)
	for i := range long {
		long[i] = PeerLoss{Prefix: "", SegsOut: 1}
	}
	if len(peerLossRows(long)) > maxPeerLossRows {
		t.Fatal("超出条数应截断")
	}
}

func TestBuildPeerLossReport(t *testing.T) {
	sums := []repo.PeerLossSum{
		{Prefix: "1.1.0.0/16", ConnsMax: 6, SegsOut: 1000, SegsRetrans: 900, BytesSent: 1000000, BytesRetrans: 900000},
		{Prefix: "2.2.0.0/16", ConnsMax: 3, SegsOut: 1000, SegsRetrans: 10},
		{Prefix: "3.3.0.0/16", ConnsMax: 3, SegsOut: 1000, SegsRetrans: 0}, // 没有重传的不单列
		{Prefix: "", ConnsMax: 50, SegsOut: 97000, SegsRetrans: 90},
	}
	r := buildPeerLossReport(1, sums)
	if r.TotalSegsOut != 100000 || r.TotalSegsRetrans != 1000 || r.TotalRetransPermille != 10 {
		t.Fatalf("整机合计不对：%+v", r)
	}
	if len(r.Peers) != 2 || r.Peers[0].Prefix != "1.1.0.0/16" || r.Peers[0].RetransPermille != 900 || r.Peers[0].ShareOfRetransPermille != 900 {
		t.Fatalf("单列网段不对：%+v", r.Peers)
	}
	// 去掉前两名后：重传 1000-910=90，发送 100000-2000=98000
	if r.RestRetransPermille == nil || *r.RestRetransPermille != 0.9 {
		t.Fatalf("去掉前几名后的重传率应为 0.9‰：%v", r.RestRetransPermille)
	}
}

func TestBuildPeerLossReportEmpty(t *testing.T) {
	r := buildPeerLossReport(1, nil)
	if r.Peers == nil || len(r.Peers) != 0 || r.RestRetransPermille != nil || r.TotalRetransPermille != 0 {
		t.Fatalf("没有数据应得到空概览：%+v", r)
	}
}

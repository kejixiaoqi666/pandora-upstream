package panel

import (
	"fmt"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"net/netip"
	"testing"
)

func TestPeerPrefix(t *testing.T) {
	cases := map[string]string{
		"203.0.113.9":           "203.0.0.0/16",
		"::ffff:203.0.113.9":    "203.0.0.0/16", // IPv4 映射的 IPv6 还原成 IPv4
		"2001:db8:1234:5678::1": "2001:db8::/32",
		"127.0.0.1":             "",
		"::1":                   "",
		"0.0.0.0":               "",
	}
	for in, want := range cases {
		if got := peerPrefix(netip.MustParseAddr(in)); got != want {
			t.Fatalf("peerPrefix(%s)=%q 期望 %q", in, got, want)
		}
	}
}

func conn(key uint64, prefix string, segs, retr uint32) connSample {
	return connSample{Key: key, Prefix: prefix, C: connCounters{SegsOut: segs, Retrans: retr, BytesSent: uint64(segs) * 1000, BytesRetrans: uint64(retr) * 1000}}
}

func byPrefix(t *testing.T, out []*nodev1.PeerLoss, prefix string) *nodev1.PeerLoss {
	t.Helper()
	for _, e := range out {
		if e.Prefix == prefix {
			return e
		}
	}
	t.Fatalf("结果里没有 %q：%v", prefix, out)
	return nil
}

func TestTrackerFirstSampleIsBaseline(t *testing.T) {
	var tr peerLossTracker
	if out := tr.Update([]connSample{conn(1, "1.1.0.0/16", 5000, 900)}); out != nil {
		t.Fatalf("第一次采样只记基线，不该有输出：%v", out)
	}
}

func TestTrackerDeltaAndTopOther(t *testing.T) {
	var tr peerLossTracker
	tr.Update([]connSample{conn(1, "1.1.0.0/16", 1000, 100), conn(2, "2.2.0.0/16", 1000, 0)})
	// 连接 1 在这个节拍多发 500 段、重传 50；连接 2 多发 300 段无重传；连接 3 是新连接，整份计数都算增量
	out := tr.Update([]connSample{conn(1, "1.1.0.0/16", 1500, 150), conn(2, "2.2.0.0/16", 1300, 0), conn(3, "1.1.0.0/16", 200, 20)})
	a := byPrefix(t, out, "1.1.0.0/16")
	if a.Conns != 2 || a.SegsOut != 700 || a.SegsRetrans != 70 || a.BytesRetrans != 70000 {
		t.Fatalf("1.1 网段增量不对：%v", a)
	}
	other := byPrefix(t, out, "")
	if other.Conns != 1 || other.SegsOut != 300 || other.SegsRetrans != 0 {
		t.Fatalf("没有重传的网段应并入 other：%v", other)
	}
	if len(out) != 2 {
		t.Fatalf("应只有 1 个单列网段加 other：%v", out)
	}
	// 没有新增量时仍返回连接数（other 里），但第三次采样完全没变：增量为 0
	out = tr.Update([]connSample{conn(1, "1.1.0.0/16", 1500, 150), conn(2, "2.2.0.0/16", 1300, 0), conn(3, "1.1.0.0/16", 200, 20)})
	for _, e := range out {
		if e.SegsOut != 0 || e.SegsRetrans != 0 {
			t.Fatalf("没有新发送时增量应为 0：%v", e)
		}
	}
}

func TestTrackerTopTenLimit(t *testing.T) {
	var tr peerLossTracker
	var base, next []connSample
	for i := 0; i < 15; i++ {
		p := fmt.Sprintf("10.%d.0.0/16", i)
		base = append(base, conn(uint64(i+1), p, 100, 0))
		next = append(next, conn(uint64(i+1), p, 200, uint32(i+1)))
	}
	tr.Update(base)
	out := tr.Update(next)
	if len(out) != peerLossTop+1 {
		t.Fatalf("应为前 %d 名加 other，实际 %d 条", peerLossTop, len(out))
	}
	if out[0].SegsRetrans != 15 || out[peerLossTop-1].SegsRetrans != 6 {
		t.Fatalf("应按重传降序：首 %d 第十 %d", out[0].SegsRetrans, out[peerLossTop-1].SegsRetrans)
	}
	if o := out[peerLossTop]; o.Prefix != "" || o.Conns != 5 || o.SegsRetrans != 1+2+3+4+5 {
		t.Fatalf("其余五个网段应并入 other：%v", o)
	}
}

func TestTrackerIgnoresEmptyPrefixAndClosedConn(t *testing.T) {
	var tr peerLossTracker
	tr.Update([]connSample{conn(1, "1.1.0.0/16", 100, 10), conn(2, "", 100, 10)})
	out := tr.Update([]connSample{conn(2, "", 500, 90)}) // 连接 1 已关闭，连接 2 是回环
	if len(out) != 0 {
		t.Fatalf("回环与已关闭连接不该出现：%v", out)
	}
}

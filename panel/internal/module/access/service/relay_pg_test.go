package service

// 自家中转合并（relay.go）的集成测试。

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

type fakeOwn struct {
	own  map[netip.Addr]bool
	err  error
	hits int
}

func (f *fakeOwn) OwnAddrs(_ context.Context, addrs []netip.Addr) (map[netip.Addr]bool, error) {
	f.hits++
	if f.err != nil {
		return nil, f.err
	}
	out := map[netip.Addr]bool{}
	for _, a := range addrs {
		if f.own[a] {
			out[a] = true
		}
	}
	return out, nil
}

// 同一份上报里服务了 ≥20 个账号的来源按中转并成 0.0.0.0：连接数、失败数照加，真用户来源不动。
func TestIngestMergesAutoDetectedRelayPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	var bs []Bucket
	for uid := int64(1); uid <= relayMinUsers; uid++ {
		bs = append(bs, bucket(uid, "198.51.100.7", "example.com", 2, 1, end))
	}
	bs = append(bs, bucket(99, "203.0.113.9", "example.com", 4, 0, end))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{window(end, bs...)}}); err != nil {
		t.Fatal(err)
	}
	q := `SELECT count(*) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND host(src) = ?`
	if n := e.count(t, ctx, q, server, "198.51.100.7"); n != 0 {
		t.Fatalf("中转的真实地址不应入库，得 %d 行", n)
	}
	// 每个账号一行（node_uid 是主键的一部分），来源都是占位地址
	if n := e.count(t, ctx, q, server, "0.0.0.0"); n != relayMinUsers {
		t.Fatalf("占位来源应有 %d 行，得 %d", relayMinUsers, n)
	}
	if n := e.count(t, ctx, q, server, "203.0.113.9"); n != 1 {
		t.Fatalf("真用户来源应原样保留，得 %d 行", n)
	}
	if n := e.count(t, ctx, `SELECT sum(conns) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND host(src) = '0.0.0.0'`, server); n != 2*relayMinUsers {
		t.Fatalf("连接数合计应不变，得 %d", n)
	}
}

// 登记在册的自家地址（少于阈值也并）；同一来源换了多个地址、同一账号同一目标并成一行（行数省下来的就是这里）。
func TestIngestMergesRegisteredOwnAddrAndCollapsesRowsPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	own := &fakeOwn{own: map[netip.Addr]bool{netip.MustParseAddr("192.0.2.10"): true, netip.MustParseAddr("192.0.2.11"): true}}
	e.svc.UseOwnAddr(own)
	end := e.now.Add(-10 * time.Minute)
	w := window(end, bucket(5, "192.0.2.10", "example.com", 3, 1, end), bucket(5, "192.0.2.11", "example.com", 4, 0, end),
		bucket(5, "203.0.113.9", "example.com", 1, 0, end))
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?)`, server); n != 2 {
		t.Fatalf("两个自家地址应并成一行，加真用户一行共 2 行，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT conns FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND host(src) = '0.0.0.0'`, server); n != 7 {
		t.Fatalf("合并后连接数应为 7，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT fail FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND host(src) = '0.0.0.0'`, server); n != 1 {
		t.Fatalf("合并后失败数应为 1，得 %d", n)
	}
}

// 登记查询出错按「不是自家」处理（不误并真用户）且不缓存；成功的结果缓存，同一地址不重复查。
// 一批地址只问一次：一份上报带多少个来源，都是一趟查询。
func TestOwnLookupIsBatchedErrorNotCachedSuccessCached(t *testing.T) {
	ctx := context.Background()
	svc := New(nil, nil)
	a, b, c := netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("192.0.2.11"), netip.MustParseAddr("2001:db8::7")
	f := &fakeOwn{own: map[netip.Addr]bool{a: true, c: true}, err: errors.New("boom")}
	svc.UseOwnAddr(f)
	all := []netip.Addr{a, b, c}
	if got := svc.ownAmong(ctx, all); len(got) != 0 || f.hits != 1 {
		t.Fatalf("查询出错应按都不是处理，一批只问一次；got=%v hits=%d", got, f.hits)
	}
	f.err = nil
	if got := svc.ownAmong(ctx, all); len(got) != 2 || !got[a] || !got[c] || got[b] || f.hits != 2 {
		t.Fatalf("出错不缓存，应重查并得到 a、c；got=%v hits=%d", got, f.hits)
	}
	if got := svc.ownAmong(ctx, all); len(got) != 2 || f.hits != 2 {
		t.Fatalf("成功结果（是与不是）都缓存，不再查；got=%v hits=%d", got, f.hits)
	}
}

package service

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

type fakeFetches struct{ rows []FetchIP }

func (f fakeFetches) FetchIPs(context.Context, time.Time, int) ([]FetchIP, error) { return f.rows, nil }

// byAddr 按地址返回不同的分类，用来核对汇总。
type byAddr map[string]ipintel.Class

func (b byAddr) ClassifySource(_ context.Context, a netip.Addr) ipintel.Class { return b[a.String()] }

func TestAnalyzeBucketsSources(t *testing.T) {
	s := New(nil, nil, nil)
	s.UseIPClass(byAddr{
		"1.1.1.1": {Kind: ipintel.KindISP, Domestic: true, ASN: 4134, ASName: "CHINANET", Country: "CN"},
		"1.1.1.2": {Kind: ipintel.KindISP, Domestic: true, ASN: 4134, ASName: "CHINANET", Country: "CN"},
		"2.2.2.2": {Kind: ipintel.KindDatacenter, ASN: 16509, ASName: "AMAZON-02", Country: "US"},
		"3.3.3.3": {Kind: ipintel.KindUnknown},
	})
	s.UseFetchSource(fakeFetches{rows: []FetchIP{{"1.1.1.1", 10}, {"1.1.1.2", 5}, {"2.2.2.2", 7}, {"3.3.3.3", 1}, {"bad", 9}}})
	a, err := s.Analyze(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if a.IPs != 4 || a.Fetches != 23 {
		t.Fatalf("不认识的 IP 不算：应为 4 个、23 次，得到 %d、%d", a.IPs, a.Fetches)
	}
	if a.Kinds[0].Key != "isp" || a.Kinds[0].IPs != 2 || a.Kinds[0].Fetches != 15 {
		t.Fatalf("住宅宽带应排第一：%+v", a.Kinds)
	}
	region := map[string]int{}
	for _, r := range a.Regions {
		region[r.Key] = r.IPs
	}
	if region["domestic"] != 2 || region["overseas"] != 1 || region["unknown"] != 1 {
		t.Fatalf("大陆与境外汇总不对：%v", region)
	}
	if a.TopASNs[0].Key != "4134" || a.TopASNs[0].Name != "CHINANET" || a.TopASNs[1].Key != "16509" {
		t.Fatalf("头部 AS 不对：%+v", a.TopASNs)
	}
	if _, err := s.Analyze(context.Background(), 31); err == nil {
		t.Fatal("天数超过 30 应报错")
	}
}

type fakeAlerter struct{ got []Alert }

func (f *fakeAlerter) NotifyAdminsDefense(_ context.Context, a Alert) (bool, error) {
	f.got = append(f.got, a)
	return true, nil
}

func TestCheckAlertsSurgeAndLeak(t *testing.T) {
	ctx := context.Background()
	s := New(nil, nil, nil)
	al := &fakeAlerter{}
	s.UseAlerter(al)
	s.now = func() time.Time { return time.Date(2026, 11, 3, 10, 30, 0, 0, time.UTC) }
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeMonitor, AlertHitsPerHour: 3, AlertLeakIPs: 5}, []model.Rule{rule(KindUA, ActionDeny, ScopeAll, "python")}))

	// 三次命中规则 → 到了每小时告警线
	for i := 0; i < 3; i++ {
		s.Check(ctx, ScopeSubscription, "1.1.1.1", "python-requests", "tok-a-aaaaaaaa")
	}
	// 一条疑似泄露（Check 里入队，这里直接放一条）
	s.leaks <- leakEvent{hash: TokenHash("tok-a-aaaaaaaa"), n: 7, ip: "1.1.1.1"}
	s.checkAlerts(ctx)
	if len(al.got) != 2 {
		t.Fatalf("应发出泄露与突增两条告警，得到 %d", len(al.got))
	}
	titles := al.got[0].Title + "|" + al.got[1].Title
	if !strings.Contains(titles, "订阅疑似泄露") || !strings.Contains(titles, "命中数突增") {
		t.Fatalf("标题不对：%s", titles)
	}
	// 告警里只有令牌指纹，不带令牌明文
	for _, a := range al.got {
		if strings.Contains(a.Detail, "tok-a-aaaaaaaa") {
			t.Fatal("告警不能带令牌明文")
		}
	}
	// 阈值为 0 不告警
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeMonitor}, nil))
	al.got = nil
	s.checkAlerts(ctx)
	if len(al.got) != 0 {
		t.Fatal("阈值为 0 不该告警")
	}
}

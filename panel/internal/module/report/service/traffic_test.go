package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 区间按站点时区（上海）的日历切，testNow 是当地 2026-03-10 10:30。
func TestNodeTrafficPeriods(t *testing.T) {
	old := time.Date(2025, 1, 5, 0, 0, 0, 0, time.UTC)
	sh := func(m time.Month, d, h int) time.Time { return time.Date(2026, m, d, h-8, 0, 0, 0, time.UTC) }
	cases := []struct {
		name        string
		q           TrafficQuery
		since       time.Time
		from, to    string
		unit        string
		start, end  time.Time
		points      int
		first, last string
	}{
		{"缺省本月", TrafficQuery{}, old, "2026-03-01", "2026-03-10", "day", sh(3, 1, 0), sh(3, 11, 0), 10, "2026-03-01", "2026-03-10"},
		{"上月", TrafficQuery{Period: "last_month"}, old, "2026-02-01", "2026-02-28", "day", sh(2, 1, 0), sh(3, 1, 0), 28, "2026-02-01", "2026-02-28"},
		{"7 天含今天", TrafficQuery{Period: "7d"}, old, "2026-03-04", "2026-03-10", "day", sh(3, 4, 0), sh(3, 11, 0), 7, "2026-03-04", "2026-03-10"},
		{"今天到这一小时", TrafficQuery{Period: "today"}, old, "2026-03-10", "2026-03-10", "hour", sh(3, 10, 0), sh(3, 11, 0), 11, "2026-03-10T00", "2026-03-10T10"},
		{"累计从最早一天按月", TrafficQuery{Period: "all"}, sh(1, 31, 5), "2026-01-31", "2026-03-10", "month", sh(1, 31, 0), sh(3, 11, 0), 3, "2026-01", "2026-03"},
		{"自定义首尾都含", TrafficQuery{Period: "custom", From: "2026-02-27", To: "2026-03-02"}, old, "2026-02-27", "2026-03-02", "day", sh(2, 27, 0), sh(3, 3, 0), 4, "2026-02-27", "2026-03-02"},
		{"92 天仍按天", TrafficQuery{Period: "custom", From: "2025-12-09", To: "2026-03-10"}, old, "2025-12-09", "2026-03-10", "day", time.Date(2025, 12, 8, 16, 0, 0, 0, time.UTC), sh(3, 11, 0), 92, "2025-12-09", "2026-03-10"},
		{"93 天按月", TrafficQuery{Period: "custom", From: "2025-12-08", To: "2026-03-10"}, old, "2025-12-08", "2026-03-10", "month", time.Date(2025, 12, 7, 16, 0, 0, 0, time.UTC), sh(3, 11, 0), 4, "2025-12", "2026-03"},
		{"没有记录的日子不画成 0", TrafficQuery{}, sh(3, 6, 23), "2026-03-01", "2026-03-10", "day", sh(3, 1, 0), sh(3, 11, 0), 5, "2026-03-06", "2026-03-10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv()
			e.ports.nodeSince = tc.since
			out, err := e.svc.NodeTraffic(context.Background(), tc.q)
			if err != nil {
				t.Fatal(err)
			}
			if out.From != tc.from || out.To != tc.to || out.Unit != tc.unit || e.ports.trafficUnit != tc.unit {
				t.Fatalf("区间 %s–%s 单位 %s（查库 %s）", out.From, out.To, out.Unit, e.ports.trafficUnit)
			}
			if c := e.ports.trafficCalls[0]; !c[0].Equal(tc.start) || !c[1].Equal(tc.end) {
				t.Fatalf("查库窗口 %v，要 [%v, %v)", c, tc.start, tc.end)
			}
			if len(out.Points) != tc.points || out.Points[0].At != tc.first || out.Points[len(out.Points)-1].At != tc.last {
				t.Fatalf("走势 %d 桶：%+v", len(out.Points), out.Points)
			}
		})
	}
}

func TestNodeTrafficInvalidQuery(t *testing.T) {
	cases := []struct {
		q     TrafficQuery
		field string
	}{
		{TrafficQuery{Period: "24h"}, "period"},
		{TrafficQuery{Period: "custom", To: "2026-03-01"}, "from"},
		{TrafficQuery{Period: "custom", From: "2026-02-30", To: "2026-03-01"}, "from"},
		{TrafficQuery{Period: "custom", From: "2026-03-01", To: "2026-03-11"}, "to"}, // 当地今天是 03-10
		{TrafficQuery{Period: "custom", From: "2026-03-05", To: "2026-03-04"}, "to"},
	}
	for _, tc := range cases {
		_, err := newTestEnv().svc.NodeTraffic(context.Background(), tc.q)
		var ve *errs.Error
		if !errors.As(err, &ve) || ve.Code != errs.ValidationFailed || ve.Fields[tc.field] == "" {
			t.Fatalf("%+v：err=%v，要 %s 上报错", tc.q, err, tc.field)
		}
	}
}

// 夏令时回拨那天当地 01 点出现两次，走势里只有一格，不把那一桶数两遍。
func TestNodeTrafficDSTDay(t *testing.T) {
	e := newTestEnv()
	e.ports.tz = "America/New_York"
	e.ports.nodeSince = time.Date(2025, 1, 5, 0, 0, 0, 0, time.UTC)
	out, err := e.svc.NodeTraffic(context.Background(), TrafficQuery{Period: "custom", From: "2025-11-02", To: "2025-11-02"})
	if err != nil {
		t.Fatal(err)
	}
	if c := e.ports.trafficCalls[0]; c[1].Sub(c[0]) != 25*time.Hour || len(out.Points) != 24 {
		t.Fatalf("窗口 %v，%d 桶", c[1].Sub(c[0]), len(out.Points))
	}
}

func TestNodeTrafficSumsAndRanks(t *testing.T) {
	e := newTestEnv()
	small, big, gone := uuid.New(), uuid.New(), uuid.New()
	shown, jp := "东京 01", "JP"
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) } // 库里给的是不带时区的当地日期
	e.ports.nodeSince = time.Date(2025, 1, 5, 0, 0, 0, 0, time.UTC)
	e.ports.nodeTraffic = []usagesvc.NodeTrafficBucket{
		{NodeID: small, At: day(2), Upload: 1, Download: 2},
		{NodeID: big, At: day(2), Upload: 10, Download: 20},
		{NodeID: big, At: day(9), Upload: 100, Download: 200},
		{NodeID: gone, At: day(9), Upload: 7, Download: 70},
	}
	e.ports.nodeLabels = map[uuid.UUID]nodesvc.NodeLabel{
		small: {Name: "s"}, big: {Name: "b", DisplayName: &shown, CountryCode: &jp}, gone: {Name: "g", Deleted: true},
	}
	out, err := e.svc.NodeTraffic(context.Background(), TrafficQuery{NodeID: &big})
	if err != nil {
		t.Fatal(err)
	}
	if e.ports.trafficNode == nil || *e.ports.trafficNode != big {
		t.Fatal("节点编号没传给查询")
	}
	if out.Upload != 118 || out.Download != 292 {
		t.Fatalf("合计 %d / %d", out.Upload, out.Download)
	}
	if p := out.Points[1]; p != (TrafficPoint{At: "2026-03-02", Upload: 11, Download: 22}) {
		t.Fatalf("03-02 %+v", p)
	}
	if p := out.Points[8]; p.Upload != 107 || p.Download != 270 {
		t.Fatalf("03-09 %+v", p)
	}
	if p := out.Points[4]; p != (TrafficPoint{At: "2026-03-05"}) {
		t.Fatalf("没有流量的日子要补 0：%+v", p)
	}
	if len(out.Items) != 3 || out.Items[0].NodeID != big || out.Items[1].NodeID != gone || out.Items[2].NodeID != small {
		t.Fatalf("排序 %+v", out.Items)
	}
	if out.Items[0].Upload != 110 || out.Items[0].Download != 220 || *out.Items[0].DisplayName != shown || out.Items[0].CountryCode != &jp || !out.Items[1].Deleted {
		t.Fatalf("条目 %+v", out.Items)
	}
}

// 还没有任何流量：不报错，走势为空、没有「最早一天」。
func TestNodeTrafficEmpty(t *testing.T) {
	for _, p := range []string{"month", "all"} {
		out, err := newTestEnv().svc.NodeTraffic(context.Background(), TrafficQuery{Period: p})
		if err != nil || out.Since != "" || out.Points == nil || len(out.Points) != 0 || out.Items == nil {
			t.Fatalf("%s：%+v %v", p, out, err)
		}
	}
}

func TestUserTrafficAggregatesAndMasks(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()

	u1 := uuid.MustParse("10000000-0000-4000-8000-000000000001")
	u2 := uuid.MustParse("10000000-0000-4000-8000-000000000002")
	subA := uuid.MustParse("20000000-0000-4000-8000-000000000001")
	subB := uuid.MustParse("20000000-0000-4000-8000-000000000002")
	subC := uuid.MustParse("20000000-0000-4000-8000-000000000003")
	subD := uuid.MustParse("20000000-0000-4000-8000-000000000004")

	e.ports.subTraffic = []usagesvc.SubscriptionTraffic{
		{SubscriptionID: subA, Upload: 10, Download: 20},
		{SubscriptionID: subB, Upload: 30, Download: 40},
		{SubscriptionID: subC, Upload: 100, Download: 0},
		{SubscriptionID: subD, Upload: 500, Download: 500},
	}
	e.ports.owners = map[uuid.UUID]uuid.UUID{
		subA: u1, subB: u1, subC: u2,
	}
	e.ports.emails = map[uuid.UUID]string{u1: "Alice@Example.TEST"}

	out, err := e.svc.UserTraffic(ctx, TrafficQuery{})
	if err != nil {
		t.Fatal(err)
	}
	// 查不到主人的订阅（subD）不进榜，仍计入合计
	if out.Upload != 640 || out.Download != 560 || len(out.Items) != 2 {
		t.Fatalf("合计 %d / %d，%d 行", out.Upload, out.Download, len(out.Items))
	}

	var u1row, u2row *UserTrafficItem
	for i := range out.Items {
		switch out.Items[i].UserID {
		case u1:
			u1row = &out.Items[i]
		case u2:
			u2row = &out.Items[i]
		}
	}
	if u1row == nil || u2row == nil {
		t.Fatal("missing user rows")
	}
	if u1row.Upload != 40 || u1row.Download != 60 || u1row.SubscriptionCount != 2 {
		t.Fatalf("u1 %+v", *u1row)
	}
	if u1row.EmailMasked != "A***@example.test" {
		t.Fatalf("u1 email %q", u1row.EmailMasked)
	}
	if u2row.EmailMasked != "***" {
		t.Fatalf("u2 email %q", u2row.EmailMasked)
	}
}

func TestUserTrafficChunksOwners(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()

	subs := make([]usagesvc.SubscriptionTraffic, 5001)
	for i := range subs {
		subs[i] = usagesvc.SubscriptionTraffic{SubscriptionID: uuid.New(), Upload: 1}
	}
	e.ports.subTraffic = subs

	_, err := e.svc.UserTraffic(ctx, TrafficQuery{})
	if err != nil {
		t.Fatal(err)
	}
	want := []int{5000, 1}
	if len(e.ports.ownerBatches) != len(want) {
		t.Fatalf("batches %v", e.ports.ownerBatches)
	}
	for i, n := range want {
		if e.ports.ownerBatches[i] != n {
			t.Fatalf("batch[%d]=%d want %d", i, e.ports.ownerBatches[i], n)
		}
	}
}

func TestMaskEmail(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"bob@example.test", "b***@example.test"},
		{"@x", "***"},
		{"x@", "***"},
		{"无at", "***"},
		{"张三@例子.test", "张***@例子.test"},
	}
	for _, tc := range cases {
		if got := maskEmail(tc.in); got != tc.want {
			t.Fatalf("%q -> %q want %q", tc.in, got, tc.want)
		}
	}
}

// 网站排行：时间段按站点时区换成日期交给 access；还没有数据时没有「最早一天」，开关状态照实带出。
func TestSiteTraffic(t *testing.T) {
	e := newTestEnv()
	e.ports.sitesOn, e.ports.siteSince = true, "2026-03-05"
	e.ports.sites = accesssvc.SiteVisits{Users: 9, Items: []accesssvc.SiteVisit{{Site: "example.com", Users: 7}}}
	out, err := e.svc.SiteTraffic(context.Background(), TrafficQuery{Period: "last_month"})
	if err != nil {
		t.Fatal(err)
	}
	if e.ports.siteRange != [2]string{"2026-02-01", "2026-02-28"} || out.From != "2026-02-01" || out.To != "2026-02-28" || out.Since != "2026-03-05" {
		t.Fatalf("区间 %v，%+v", e.ports.siteRange, out.TrafficRange)
	}
	if !out.Enabled || out.Users != 9 || len(out.Items) != 1 || out.Items[0] != (SiteTrafficItem{Site: "example.com", Users: 7}) {
		t.Fatalf("%+v", out)
	}
	out, err = newTestEnv().svc.SiteTraffic(context.Background(), TrafficQuery{Period: "all"})
	if err != nil || out.Enabled || out.Since != "" || out.Items == nil {
		t.Fatalf("空数据 %+v %v", out, err)
	}
}

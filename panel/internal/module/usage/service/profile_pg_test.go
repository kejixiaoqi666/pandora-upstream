package service

// 在线设备每日历史、来源反查、账号节点使用、行为规则事实的 PostgreSQL 集成测试。
// 扫描类来源怎么从防御小时汇总里挑（只算扫描类场景）在 node 的 TestScannerSourcesPG。

import (
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

func addrs(ss ...string) []netip.Addr {
	out := make([]netip.Addr, 0, len(ss))
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func TestUsageDailyHoldersAndRefreshPG(t *testing.T) {
	e, ctx := newUsageEnv(t)
	f := newUsageFixture(t, ctx, e)
	base := e.svc.now()
	record := func(at time.Time, entries ...OnlineEntry) {
		t.Helper()
		if err := e.svc.RecordOnline(ctx, entries, at); err != nil {
			t.Fatal(err)
		}
	}
	// A、B 两个账号在同一个节点上用过同一个来源地址（映射写法与纯 v4 写法是同一设备）
	record(base, OnlineEntry{NodeID: f.n1, UID: f.uidA, IPs: addrs("203.0.113.7", "203.0.113.8")},
		OnlineEntry{NodeID: f.n1, UID: f.uidB, IPs: addrs("::ffff:203.0.113.7")})
	if n := e.count(t, ctx, `SELECT count(*) FROM node_usage_daily WHERE node_id = ?`, f.n1); n != 3 {
		t.Fatalf("应 3 行 (A×2, B×1)，得 %d", n)
	}

	hs, err := e.svc.DeviceHolders(ctx, "203.0.113.7", 7)
	if err != nil || len(hs) != 2 {
		t.Fatalf("两个订阅用过 203.0.113.7：%+v %v", hs, err)
	}
	if hs, _ = e.svc.DeviceHolders(ctx, "203.0.113.9", 7); len(hs) != 0 {
		t.Fatalf("没人用过的地址应为空：%+v", hs)
	}
	if hs, err = e.svc.DeviceHolders(ctx, "not-an-ip", 7); err != nil || len(hs) != 0 {
		t.Fatalf("非法地址按没有处理：%+v %v", hs, err)
	}

	// 刷新节奏：2 分钟内重复上报不加次数，满 2 分钟才加
	hits := func() int64 {
		return e.count(t, ctx, `SELECT sum(hits) FROM node_usage_daily WHERE node_id = ? AND subscription_id = ?`, f.n1, f.subB)
	}
	record(base.Add(time.Minute), OnlineEntry{NodeID: f.n1, UID: f.uidB, IPs: addrs("203.0.113.7")})
	if got := hits(); got != 1 {
		t.Fatalf("1 分钟内不刷新，hits=%d", got)
	}
	record(base.Add(3*time.Minute), OnlineEntry{NodeID: f.n1, UID: f.uidB, IPs: addrs("203.0.113.7")})
	if got := hits(); got != 2 {
		t.Fatalf("满窗口后 hits 应加一，得 %d", got)
	}
}

// AccountUsage 按订阅取 30 天流量（行为判定每 10 分钟逐个候选账号调一次）。主键以 hour_start 开头，
// 没有以 subscription_id 开头的索引时每次都扫整张表，生产上单条 210–2500 ms（12-10 slow sql）。
func TestUserTrafficHourlyIndexedBySubscriptionPG(t *testing.T) {
	d := testkit.DB(t)
	var n int64
	if err := d.Base().Raw(`SELECT count(*) FROM pg_index i
	  JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
	 WHERE i.indrelid = 'node_user_traffic_hourly'::regclass AND i.indisvalid AND a.attname = 'subscription_id'`).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("node_user_traffic_hourly 缺少以 subscription_id 开头的索引，按订阅取流量会扫整张表")
	}
}

func TestAccountUsageAndRuleFactsPG(t *testing.T) {
	e, ctx := newUsageEnv(t)
	f := newUsageFixture(t, ctx, e)
	base := e.svc.now()
	manyIPs := make([]string, 0, 10)
	for i := 1; i <= 10; i++ {
		manyIPs = append(manyIPs, netip.AddrFrom4([4]byte{198, 51, 100, byte(i)}).String())
	}
	// 连续两天、每天 10 个不同来源地址 → 命中多设备天数
	for day := 0; day < 2; day++ {
		if err := e.svc.RecordOnline(ctx, []OnlineEntry{{NodeID: f.n1, UID: f.uidA, IPs: addrs(manyIPs...)}}, base.AddDate(0, 0, day)); err != nil {
			t.Fatal(err)
		}
	}
	e.svc.now = func() time.Time { return base.AddDate(0, 0, 1) }

	u, err := e.svc.AccountUsage(ctx, []uuid.UUID{f.subA}, 7)
	if err != nil || len(u.Days) != 2 || u.Days[0].Devices != 10 || u.Days[0].Nodes != 1 {
		t.Fatalf("账号使用：%+v %v", u, err)
	}
	if len(u.Nodes) != 1 || u.Nodes[0].NodeID != f.n1 || u.Nodes[0].Devices != 10 || u.Nodes[0].Days != 2 {
		t.Fatalf("节点分布：%+v", u.Nodes)
	}
	if empty, err := e.svc.AccountUsage(ctx, nil, 7); err != nil || len(empty.Days) != 0 {
		t.Fatalf("没有订阅应为空：%+v %v", empty, err)
	}

	// 扫描关联：198.51.100.3 被节点防御层记过端口扫描信号；没人用过的扫描来源不关联
	seen := base.Truncate(time.Hour).Add(time.Hour)
	facts, err := e.svc.RuleFacts(ctx, []ScannerSource{
		{Source: "198.51.100.3", Events: 5, Scenarios: []int{11}, LastSeen: seen},
		{Source: "192.0.2.77", Events: 40, Scenarios: []int{9}, LastSeen: seen},
	})
	if err != nil {
		t.Fatal(err)
	}
	if facts.DeviceDays[f.subA] != 2 || facts.MaxDevices[f.subA] != 10 {
		t.Fatalf("多设备事实：%+v", facts)
	}
	if _, ok := facts.DeviceDays[f.subB]; ok {
		t.Fatalf("B 没有多设备事实：%+v", facts.DeviceDays)
	}
	link, ok := facts.Scanner[f.subA]
	if !ok || link.Events != 5 || len(link.Scenarios) != 1 || link.Scenarios[0] != 11 || !link.LastSeen.Equal(seen) {
		t.Fatalf("扫描关联：%+v", facts.Scanner)
	}
	if len(facts.Scanner) != 1 {
		t.Fatalf("没人用过的扫描来源不该关联：%+v", facts.Scanner)
	}
	if none, err := e.svc.RuleFacts(ctx, nil); err != nil || len(none.Scanner) != 0 {
		t.Fatalf("没有扫描来源时不关联：%+v %v", none.Scanner, err)
	}
}

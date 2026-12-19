package service

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

type stubDisconnectFloor struct {
	until  time.Time
	floors map[uuid.UUID]int
}

func (s *stubDisconnectFloor) ActiveDisconnectFloors(_ context.Context, now time.Time) (map[uuid.UUID]int, error) {
	if !now.Before(s.until) {
		return nil, nil
	}
	return s.floors, nil
}

func TestSourceKindCheckConstraintsPG(t *testing.T) {
	d := testkit.DB(t)
	kinds := []string{
		SourceKindResMob,
		SourceKindDatacenter,
		SourceKindOwn,
		SourceKindRelay,
		SourceKindUnknown,
	}
	testkit.AssertCheckValues(t, d, "node_alive_ips", "source_kind", kinds)
	testkit.AssertCheckValues(t, d, "node_usage_daily", "source_kind", kinds)
}

func TestOnlineSourceKindFilteringAndDisconnectFloorPG(t *testing.T) {
	e, ctx := newUsageEnv(t)
	f := newUsageFixture(t, ctx, e)
	base := e.svc.now()

	ownIP := netip.MustParseAddr("192.0.2.10")
	relayIP := netip.MustParseAddr("203.0.113.250")
	dcIP := netip.MustParseAddr("198.51.100.20")
	home1 := netip.MustParseAddr("198.51.100.31")
	home2 := netip.MustParseAddr("198.51.100.32")
	mob1 := netip.MustParseAddr("198.51.100.33")

	// 先在未接分类器时记一次 home1（unknown），随后接上分类器验证 unknown -> res_mob 晋升、且 res_mob 不被 unknown 覆盖。
	if err := e.svc.RecordOnline(ctx, []OnlineEntry{{NodeID: f.n1, UID: f.uidA, IPs: []netip.Addr{home1}}}, base); err != nil {
		t.Fatal(err)
	}

	cl := &stubSourceClassifier{
		own: map[netip.Addr]bool{ownIP: true},
		classes: map[netip.Addr]ipintel.Class{
			relayIP: {Kind: ipintel.KindDatacenter},
			dcIP:    {Kind: ipintel.KindDatacenter},
			home1:   {Kind: ipintel.KindISP, Domestic: true},
			home2:   {Kind: ipintel.KindISP, Domestic: true},
			mob1:    {Kind: ipintel.KindMobile},
		},
	}
	e.svc.UseSourceClassifier(cl)

	// 造满 20 个订阅同批命中 relayIP，触发共用中转识别（relay）。
	entries := []OnlineEntry{
		{NodeID: f.n1, UID: f.uidA, IPs: []netip.Addr{ownIP, relayIP, dcIP, home1, home2, mob1}},
		{NodeID: f.n2, UID: f.uidB, IPs: []netip.Addr{ownIP, relayIP, home1}},
	}
	for i := 0; i < 18; i++ {
		_, uid := seedUsageSub(t, ctx, e)
		entries = append(entries, OnlineEntry{NodeID: f.n1, UID: uid, IPs: []netip.Addr{relayIP}})
	}
	if err := e.svc.RecordOnline(ctx, entries, base.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}

	// 验证 res_mob 不会被后续无分类器的 unknown 降级。
	e.svc.UseSourceClassifier(nil)
	if err := e.svc.RecordOnline(ctx, []OnlineEntry{{NodeID: f.n1, UID: f.uidA, IPs: []netip.Addr{home1}}}, base.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var homeKind string
	h1Hash, err := e.svc.deviceHash(home1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT source_kind FROM node_alive_ips WHERE node_id = ? AND subscription_id = ? AND encode(ip_hash, 'hex') = ?`,
		f.n1, f.subA, h1Hash).Scan(&homeKind); err != nil {
		t.Fatal(err)
	}
	if homeKind != SourceKindResMob {
		t.Fatalf("已识别的 res_mob 不应被 unknown 覆盖，得 %q", homeKind)
	}

	since := base.Add(-5 * time.Minute)
	// subA 总共上报了 6 个 IP（含 ownIP + relayIP），排除 own/relay 后清洁在线出口数应为 4（dcIP + home1 + home2 + mob1）；
	// subB 上报了 ownIP + relayIP + home1，排除 own/relay 后应为 1；其余 18 个纯 relay 订阅应被完全剔除。
	counts, err := e.svc.DeviceCounts(ctx, []uuid.UUID{f.subA, f.subB}, since)
	if err != nil {
		t.Fatal(err)
	}
	if counts[f.subA] != 4 || counts[f.subB] != 1 {
		t.Fatalf("DeviceCounts 应剔除 own/relay：%+v", counts)
	}
	// 后台按在线设备排序一次交上万用户的全部订阅：超过 PG 单条语句 65535 个参数也要照常算（展开的 IN ? 会报错）
	many := []uuid.UUID{f.subA, f.subB}
	for range 70000 {
		many = append(many, uuid.New())
	}
	counts, err = e.svc.DeviceCounts(ctx, many, since)
	if err != nil {
		t.Fatalf("7 万份订阅一起问应照常返回：%v", err)
	}
	if len(counts) != 2 || counts[f.subA] != 4 || counts[f.subB] != 1 {
		t.Fatalf("7 万份订阅一起问的结果应与只问两份相同：%+v", counts)
	}

	above, err := e.svc.DeviceCountsAbove(ctx, since, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(above) != 1 || above[f.subA] != 4 {
		t.Fatalf("DeviceCountsAbove(>2) 应只含 subA=4，得 %+v", above)
	}

	overview, err := e.svc.OnlineDevices(ctx, since, 10)
	if err != nil || len(overview) != 2 || overview[0].SubscriptionID != f.subA || overview[0].Online != 4 ||
		overview[1].SubscriptionID != f.subB || overview[1].Online != 1 {
		t.Fatalf("OnlineDevices 应排除纯 relay 订阅并剔除 own/relay 计数：%+v %v", overview, err)
	}

	cleanAll, err := e.svc.CleanOnlineExitCounts(ctx, since)
	if err != nil || len(cleanAll) != 2 || cleanAll[0].SubscriptionID != f.subA || cleanAll[0].Online != 4 {
		t.Fatalf("CleanOnlineExitCounts 应返回无截断的清洁在线计数：%+v %v", cleanAll, err)
	}

	bd, err := e.svc.UsageKindBreakdown(ctx, []uuid.UUID{f.subA}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if bd.ResMob != 3 || bd.Datacenter != 1 || bd.Own != 1 || bd.Relay != 1 || bd.Unknown != 0 {
		t.Fatalf("UsageKindBreakdown 分布不符：%+v", bd)
	}

	// 挂载 5 分钟短时断连租约：subB 当前只有 1 台在线（<= minCount 2），租约期内仍保持 floor=5；5 分钟到期后自动消失恢复。
	leaseUntil := base.Add(5 * time.Minute)
	e.svc.UseDisconnectFloor(&stubDisconnectFloor{
		until:  leaseUntil,
		floors: map[uuid.UUID]int{f.subB: 5},
	})
	aboveDuringLease, err := e.svc.DeviceCountsAbove(ctx, since, 2)
	if err != nil {
		t.Fatal(err)
	}
	if aboveDuringLease[f.subB] != 5 || aboveDuringLease[f.subA] != 4 {
		t.Fatalf("租约生效期内 subB 应保持 floor=5：%+v", aboveDuringLease)
	}
	e.svc.now = func() time.Time { return leaseUntil.Add(time.Second) }
	aboveAfterLease, err := e.svc.DeviceCountsAbove(ctx, since, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, stillBlocked := aboveAfterLease[f.subB]; stillBlocked {
		t.Fatalf("5 分钟租约到期后 subB 应自动恢复：%+v", aboveAfterLease)
	}

	// 验证已有 res_mob 行后续识别为自有出口（own）时在两张表中均晋升为 own。
	e.svc.UseSourceClassifier(&stubSourceClassifier{own: map[netip.Addr]bool{home2: true}})
	if err := e.svc.RecordOnline(ctx, []OnlineEntry{{NodeID: f.n1, UID: f.uidA, IPs: []netip.Addr{home2}}}, base.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	h2Hash, err := e.svc.deviceHash(home2)
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"node_alive_ips", "node_usage_daily"} {
		var gotKind string
		if err := e.row(ctx, `SELECT source_kind FROM `+tbl+` WHERE node_id = ? AND subscription_id = ? AND encode(ip_hash, 'hex') = ?`,
			f.n1, f.subA, h2Hash).Scan(&gotKind); err != nil {
			t.Fatal(err)
		}
		if gotKind != SourceKindOwn {
			t.Fatalf("%s 中 res_mob 命中自有地址后应晋升为 own，得 %q", tbl, gotKind)
		}
	}
}

func TestRuleFactsCleanResidentialAndScannerSuppressionPG(t *testing.T) {
	e, ctx := newUsageEnv(t)
	f := newUsageFixture(t, ctx, e)
	subC, uidC := seedUsageSub(t, ctx, e)
	subScanner, uidScanner := seedUsageSub(t, ctx, e)
	base := e.svc.now()

	ownScannerIP := netip.MustParseAddr("192.0.2.50")
	sharedRelayScannerIP := netip.MustParseAddr("203.0.113.88")
	dedicatedScannerIP := netip.MustParseAddr("198.51.100.199")
	sharedHomeIP := netip.MustParseAddr("198.51.100.150")

	classes := map[netip.Addr]ipintel.Class{
		sharedRelayScannerIP: {Kind: ipintel.KindDatacenter},
		dedicatedScannerIP:   {Kind: ipintel.KindDatacenter},
		sharedHomeIP:         {Kind: ipintel.KindISP, Domestic: true},
	}
	var dcHops, resNets []netip.Addr
	for i := 1; i <= 10; i++ {
		dc := netip.AddrFrom4([4]byte{198, 51, 100, byte(i)})
		classes[dc] = ipintel.Class{Kind: ipintel.KindDatacenter}
		dcHops = append(dcHops, dc)

		res := netip.AddrFrom4([4]byte{203, 0, 113, byte(i)})
		classes[res] = ipintel.Class{Kind: ipintel.KindMobile}
		resNets = append(resNets, res)
	}

	e.svc.UseSourceClassifier(&stubSourceClassifier{
		own:     map[netip.Addr]bool{ownScannerIP: true},
		classes: classes,
	})

	// 连续两天：
	// - subA 有 10 个机房跃点 IP + 自有 IP + 共用出口 IP（无达标家宽设备数）-> 不应命中多设备规则；
	// - subB 有 11 个移动/家宽 IP（10 个移动 + 1 个共用家宽）-> 命中多设备规则（2 天、峰值 11）；
	// - subA/subB/subC 三方共用 sharedRelayScannerIP（机房，且后面被防御层标扫描）与 sharedHomeIP（家宽）。
	for day := 0; day < 2; day++ {
		at := base.AddDate(0, 0, day)
		subAIPs := append([]netip.Addr{ownScannerIP, sharedRelayScannerIP, sharedHomeIP}, dcHops...)
		subBIPs := append([]netip.Addr{sharedRelayScannerIP, sharedHomeIP}, resNets...)
		if err := e.svc.RecordOnline(ctx, []OnlineEntry{
			{NodeID: f.n1, UID: f.uidA, IPs: subAIPs},
			{NodeID: f.n1, UID: f.uidB, IPs: subBIPs},
			{NodeID: f.n1, UID: uidC, IPs: []netip.Addr{sharedRelayScannerIP, sharedHomeIP}},
			{NodeID: f.n1, UID: uidScanner, IPs: []netip.Addr{dedicatedScannerIP}},
		}, at); err != nil {
			t.Fatal(err)
		}
	}
	e.svc.now = func() time.Time { return base.AddDate(0, 0, 1) }

	seen := base.Add(time.Hour)
	facts, err := e.svc.RuleFacts(ctx, []ScannerSource{
		{Source: ownScannerIP.String(), Events: 120, Scenarios: []int{9}, LastSeen: seen},
		{Source: sharedRelayScannerIP.String(), Events: 45, Scenarios: []int{11}, LastSeen: seen},
		{Source: dedicatedScannerIP.String(), Events: 12, Scenarios: []int{12}, LastSeen: seen},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 机房跃点与自有出口已被 UsageDeviceCounts 过滤：subA 不触发多设备，subB（10+1 家宽/移动）正常触发。
	if _, exists := facts.DeviceDays[f.subA]; exists {
		t.Fatalf("仅机房跃点满 10 个的 subA 不应触发多设备规则：%+v", facts.DeviceDays)
	}
	if facts.DeviceDays[f.subB] != 2 || facts.MaxDevices[f.subB] != 11 {
		t.Fatalf("家宽/移动多设备 subB 应为 2 天 / 峰值 11，得 days=%d max=%d", facts.DeviceDays[f.subB], facts.MaxDevices[f.subB])
	}

	// SharedWith 只统计清洁家宽/移动设备键（sharedHomeIP 被 3 个订阅共用 -> 其他订阅数 = 2）。
	if facts.SharedWith[f.subA] != 2 || facts.SharedWith[f.subB] != 2 || facts.SharedWith[subC] != 2 {
		t.Fatalf("清洁共用设备键 SharedWith 应为 2：%+v", facts.SharedWith)
	}

	// 扫描关联：ownScannerIP 因自有地址被剔除；sharedRelayScannerIP 因 ≥3 订阅共用被整组抑制（SuppressedShared=1），
	// subA / subB / subC 三个正常订阅均不被栽赃；唯独独享扫描源 subScanner 被准确命中。
	if facts.SuppressedShared != 1 {
		t.Fatalf("SuppressedShared 应为 1，得 %d", facts.SuppressedShared)
	}
	for _, innocent := range []uuid.UUID{f.subA, f.subB, subC} {
		if link, framed := facts.Scanner[innocent]; framed {
			t.Fatalf("正常订阅 %s 不应因自有或共用出口被误标扫描关联：%+v", innocent, link)
		}
	}
	link, ok := facts.Scanner[subScanner]
	if !ok || link.Events != 12 || len(link.Scenarios) != 1 || link.Scenarios[0] != 12 {
		t.Fatalf("独享扫描订阅应被命中：%+v", facts.Scanner)
	}
}

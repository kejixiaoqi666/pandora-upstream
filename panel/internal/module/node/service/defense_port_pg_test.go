package service

// node 给节点防御（security 模块）的端口实现的 PostgreSQL 集成测试（2026-11-12 批 4.5b）：在线入账交过去的认证来源、
// 保留期委托、服务器 / 节点 / 权限组事实、DDNS 解析的自家地址、灰名单名单的拉取与守卫。security 一侧拿到这些之后怎么用，
// 在 security 的测试里（那边用读 node repo 的测试替身，因为 node 的 service 引用了 security，那边不能反过来引用）。

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 在线入账只把留下的条目（本服务器、名单内）的地址按顺序交给 security 记认证来源；名单外、别的服务器的不交。
func TestIngestOnlinePassesAuthSourcesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	ip := netip.MustParseAddr
	kept := []netip.Addr{ip("1.2.3.4"), ip("::ffff:1.2.3.4"), ip("2001:db8::1")}
	entries := []OnlineEntry{
		{NodeID: f.n1, UID: f.uidA, IPs: kept},
		{NodeID: f.n2, UID: f.uidB, IPs: []netip.Addr{ip("1.2.3.99")}}, // 名单外
		{NodeID: f.nx, UID: f.uidA, IPs: []netip.Addr{ip("1.2.3.98")}}, // 别的服务器
	}
	if err := e.svc.IngestOnline(ctx, f.server, entries, f.members); err != nil {
		t.Fatal(err)
	}
	if len(e.defense.auth) != 1 || !slices.Equal(e.defense.auth[0], kept) {
		t.Fatalf("应只交本服务器名单内的地址：%v", e.defense.auth)
	}
}

// 三张防御表的保留期清理委托给 security，结果原样返回；node 自己的表不经过它。
func TestPurgeRetentionDelegatesDefenseTablesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	for _, table := range []string{"node_defense_hourly", "node_defense_watermarks", "node_defense_auth_sources"} {
		n, err := e.svc.PurgeRetention(ctx, table, time.Now(), 100)
		if err != nil || n != 7 {
			t.Fatalf("%s：%d %v", table, n, err)
		}
	}
	if _, err := e.svc.PurgeRetention(ctx, "node_metrics", time.Now(), 100); err != nil {
		t.Fatal(err)
	}
	want := []string{"node_defense_hourly", "node_defense_watermarks", "node_defense_auth_sources"}
	if !slices.Equal(e.defense.purged, want) {
		t.Fatalf("委托的表不对：%v", e.defense.purged)
	}
}

// 服务器名只给在役的（草稿、已退役、已删除不给）；节点名含已删除的（节点给 name，不是展示名）；权限组给名字与是否停用；不存在的 id 不出现。
// 服务器与权限组的对应只取未删除的服务器与未删除的节点，没挂池的服务器也出现，同一对只出一次。
func TestDefenseFactsPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	s1, s2, sDel := seedTrafficServer(t, ctx, e), seedTrafficServer(t, ctx, e), seedTrafficServer(t, ctx, e)
	e.mustExec(t, ctx, `UPDATE servers SET name = 'srv-a', status = 'ready' WHERE id = ?`, s1)
	e.mustExec(t, ctx, `UPDATE servers SET deleted_at = now() WHERE id = ?`, sDel)
	n1, n2, nDel := seedTrafficNode(t, ctx, e, &s1, "1"), seedTrafficNode(t, ctx, e, &s1, "1"), seedTrafficNode(t, ctx, e, &s1, "1")
	nOther := seedTrafficNode(t, ctx, e, &sDel, "1")
	e.mustExec(t, ctx, `UPDATE nodes SET name = 'node-a', display_name = '展示名' WHERE id = ?`, n1)
	e.mustExec(t, ctx, `UPDATE nodes SET serving_status = 'retired', retired_at = now(), deleted_at = now() WHERE id = ?`, nDel)
	pool := func(status string) uuid.UUID {
		var id uuid.UUID
		code := poolRandName(t, "dp")
		if err := e.row(ctx, `INSERT INTO node_pools (code, name, status) VALUES (?, ?, ?) RETURNING id`, code, "池 "+code, status).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	pA, pB, pOff := pool("active"), pool("active"), pool("disabled")
	for _, m := range [][2]uuid.UUID{{n1, pA}, {n2, pA}, {n2, pB}, {nDel, pOff}, {nOther, pOff}} {
		e.mustExec(t, ctx, `INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)`, m[0], m[1])
	}
	missing := uuid.New()

	// 服务器名只给在役的：s2 是草稿、sDel 已删除，都不出现
	names, err := e.svc.DefenseServerNames(ctx, []uuid.UUID{s1, s2, sDel, missing})
	if err != nil || len(names) != 1 || names[s1] != "srv-a" {
		t.Fatalf("服务器名：%v %v", names, err)
	}
	nn, err := e.svc.DefenseNodeNames(ctx, []uuid.UUID{n1, nDel, missing})
	if err != nil || len(nn) != 2 || nn[n1] != "node-a" || nn[nDel] == "" {
		t.Fatalf("节点名：%v %v", nn, err)
	}
	pools, err := e.svc.DefensePools(ctx, []uuid.UUID{pA, pOff, missing})
	if err != nil || len(pools) != 2 || pools[pA].Disabled || !pools[pOff].Disabled || !strings.HasPrefix(pools[pA].Name, "池 ") {
		t.Fatalf("权限组：%+v %v", pools, err)
	}
	servers, pairs, err := e.svc.DefenseServerPools(ctx, []uuid.UUID{s1, s2, sDel, missing})
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(servers, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	wantServers := []uuid.UUID{s1, s2}
	slices.SortFunc(wantServers, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	if !slices.Equal(servers, wantServers) {
		t.Fatalf("服务器应只有未删除的两台：%v", servers)
	}
	got := map[securitysvc.ServerPool]int{}
	for _, p := range pairs {
		got[p]++
	}
	if len(pairs) != 2 || got[securitysvc.ServerPool{ServerID: s1, PoolID: pA}] != 1 || got[securitysvc.ServerPool{ServerID: s1, PoolID: pB}] != 1 {
		t.Fatalf("池对应应是 s1→A、s1→B 各一次（删掉的节点与服务器不算）：%+v", pairs)
	}
	if s, p, err := e.svc.DefenseServerPools(ctx, nil); err != nil || s != nil || p != nil {
		t.Fatalf("空 id 不读库：%v %v %v", s, p, err)
	}
}

// 填了 DDNS 域名的服务器：自家地址按域名现解析，不信库里记的旧 IP；解析不出来才退回库里的；解析结果会缓存。
// （原在 node 的防御豁免测试里，随防御迁到 security 后，解析留在 node，经 DefenseInfraAddrs 给过去。）
func TestInfraAddrsFollowDDNSPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	svc := e.svc
	srv := seedTrafficServer(t, ctx, e)
	e.mustExec(t, ctx, `UPDATE servers SET public_ipv4 = '198.51.100.7', ddns_host = 'home.example.com' WHERE id = ?`, srv)
	calls := 0
	svc.lookupIP = func(_ context.Context, host string) ([]netip.Addr, error) {
		calls++
		if host != "home.example.com" {
			t.Fatalf("解析了不该解析的域名 %s", host)
		}
		return []netip.Addr{netip.MustParseAddr("203.0.113.40")}, nil
	}
	got, err := svc.DefenseInfraAddrs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "203.0.113.40") || slices.Contains(got, "198.51.100.7") {
		t.Fatalf("应只用域名解析出的地址，不用库里的旧 IP：%v", got)
	}
	if _, err := svc.DefenseInfraAddrs(ctx); err != nil || calls != 1 {
		t.Fatalf("第二次应走缓存：calls=%d err=%v", calls, err)
	}

	// 解析失败退回库里记的
	svc.ddns = ddnsCache{}
	svc.lookupIP = func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("nxdomain") }
	if got, err = svc.DefenseInfraAddrs(ctx); err != nil || !slices.Contains(got, "198.51.100.7") {
		t.Fatalf("解析失败应退回库里的地址：%v %v", got, err)
	}
	// 名单拉黑的精确豁免不信旧 IP：解析失败的服务器整台不列
	if got, err = svc.DefenseInfraExactAddrs(ctx); err != nil || slices.Contains(got, "198.51.100.7") {
		t.Fatalf("解析失败时精确地址不该有库里的旧 IP：%v %v", got, err)
	}
}

func greyListText(n int, base string) []byte {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "%s.%d.0/24\n", base, i*2) // 隔一个放一个，互不相邻
	}
	return []byte(b.String())
}

// greyListEnv 只有一个灰名单名单 grey_scanners（L3），数据源是本地 httptest 服务；不碰缺省的 Tor / 云名单。
func greyListEnv(t *testing.T) (*Service, context.Context, *intelSource) {
	t.Helper()
	e, ctx := newTrafficEnv(t)
	src := newIntelSource(t, greyListText(30, "198.51"))
	e.svc.UseIPListSources([]ipListSource{}, src.srv.Client(), ipintel.DefaultListLimits)
	e.svc.UseGreyLists([]securitysvc.GreylistList{{Name: "scanners", URL: src.srv.URL, Level: 3}})
	return e.svc, ctx, src
}

func greySetLen(t *testing.T, svc *Service, ctx context.Context) int {
	t.Helper()
	set := svc.DefenseGreyListSet(ctx, "grey_scanners")
	if set == nil {
		return 0
	}
	return len(set.Prefixes())
}

// 灰名单名单的拉取守卫与回滚：残缺数据与大幅缩水都被拒绝，已在用的数据照旧。（原在 node 的灰名单测试里。）
func TestGreyListImportShrinkGuardPG(t *testing.T) {
	svc, ctx, src := greyListEnv(t)
	// 基础名单的刷新（归 security.ip_intel_fetch 管）不拉灰名单。
	if n, err := svc.RefreshIPLists(ctx); err != nil || n != 0 || greySetLen(t, svc, ctx) != 0 {
		t.Fatalf("基础名单刷新不该拉灰名单：%d %v", n, err)
	}
	if n, err := svc.RefreshGreyLists(ctx); err != nil || n != 1 {
		t.Fatalf("首次导入：%d %v", n, err)
	}
	if n := greySetLen(t, svc, ctx); n != 30 {
		t.Fatalf("首次应有 30 条，得 %d", n)
	}
	// 缩水到 8 条：低于下限 20 → 拒绝
	src.set(greyListText(8, "198.51"), `"v2"`)
	if _, err := svc.RefreshGreyLists(ctx); err == nil || !strings.Contains(err.Error(), "规模过小") {
		t.Fatalf("低于下限应被拒绝：%v", err)
	}
	// 缩水到 22 条（相对旧版缩了 27%，在 60% 内）→ 接受
	src.set(greyListText(22, "198.51"), `"v3"`)
	if n, err := svc.RefreshGreyLists(ctx); err != nil || n != 1 {
		t.Fatalf("合理缩水应接受：%d %v", n, err)
	}
	// 相对缩水：先涨到 100 再缩到 30（缩水 70% > 60%）
	src.set(greyListText(100, "198.52"), `"v4"`)
	if _, err := svc.RefreshGreyLists(ctx); err != nil {
		t.Fatal(err)
	}
	src.set(greyListText(30, "198.52"), `"v5"`)
	if _, err := svc.RefreshGreyLists(ctx); err == nil || !strings.Contains(err.Error(), "缩水") {
		t.Fatalf("相对旧版缩水过多应被拒绝：%v", err)
	}
	if n := greySetLen(t, svc, ctx); n != 100 {
		t.Fatalf("被拒绝的数据不该影响在用的灰名单：%d", n)
	}
	// 坏数据整份拒绝
	src.set([]byte("198.52.0.0/24\nnot-an-ip\n"), `"v6"`)
	if _, err := svc.RefreshGreyLists(ctx); err == nil {
		t.Fatal("有坏行应整份拒绝")
	}
	// 过宽的前缀整份拒绝（0.0.0.0/0 一条就能把所有人放进灰名单）
	src.set([]byte("0.0.0.0/0\n"), `"v7"`)
	if _, err := svc.RefreshGreyLists(ctx); err == nil {
		t.Fatal("过宽的前缀应整份拒绝")
	}
}

// 灰名单名单不是 Tor / 云名单：不参与来源分类；经端口给 security 的配置、数据与状态对得上。
func TestGreyListsPortPG(t *testing.T) {
	svc, ctx, _ := greyListEnv(t)
	if svc.DefenseGreyListSet(ctx, "grey_scanners") != nil {
		t.Fatal("还没拉到时应没有数据")
	}
	if _, err := svc.RefreshGreyLists(ctx); err != nil {
		t.Fatal(err)
	}
	if tor, cloud := svc.ListHits(ctx, netip.MustParseAddr("198.51.0.9")); tor || cloud != "" {
		t.Fatalf("灰名单命中不该被当成 Tor 或云：tor=%v cloud=%q", tor, cloud)
	}
	if gl := svc.DefenseGreyLists(ctx); len(gl) != 1 || gl[0] != (securitysvc.GreyList{Name: "grey_scanners", Short: "scanners", Grey: 3}) {
		t.Fatalf("灰名单配置：%+v", gl)
	}
	if set := svc.DefenseGreyListSet(ctx, "grey_scanners"); set == nil || !set.Contains(netip.MustParseAddr("198.51.0.9")) {
		t.Fatal("应能取到灰名单数据")
	}
	if svc.DefenseGreyListSet(ctx, "grey_nope") != nil {
		t.Fatal("不存在的名单应为 nil")
	}
	ls, err := svc.DefenseListStatus(ctx)
	if err != nil || len(ls) != 1 || ls[0].Name != "grey_scanners" || !ls[0].Loaded || ls[0].Rows4 != 30 {
		t.Fatalf("名单状态：%+v %v", ls, err)
	}
}

// UseGreyLists 把配置装成名单来源（带 grey_ 前缀、拉取守卫的下限与缩水比例），附在缺省名单之后；非灰名单的名单不经端口给出。
func TestUseGreyListsBuildsSources(t *testing.T) {
	svc := &Service{}
	svc.UseGreyLists([]securitysvc.GreylistList{
		{Name: "scanners", URL: "https://lists.example.com/s.txt", Level: 3},
		{Name: "abuse", URL: "https://lists.example.com/a.txt", Level: 2},
	})
	ex := svc.lists.extra
	if len(ex) != 2 || ex[0].Name != "grey_scanners" || ex[0].Short != "scanners" || ex[0].URL != "https://lists.example.com/s.txt" || ex[0].Grey != 3 ||
		ex[1].Name != "grey_abuse" || ex[1].Grey != 2 || ex[0].MinRows != greyListMinRows || ex[0].MaxShrink != greyListMaxShrink || ex[0].Parse == nil {
		t.Fatalf("来源不对：%+v", ex)
	}
	if srcs, _, _ := svc.lists.config(); len(srcs) != len(defaultIPLists)+2 {
		t.Fatalf("基础名单之外应附上灰名单名单：%d", len(srcs))
	}
	if gl := svc.DefenseGreyLists(context.Background()); len(gl) != 2 || gl[1].Name != "grey_abuse" {
		t.Fatalf("只给灰名单名单：%+v", gl)
	}
}

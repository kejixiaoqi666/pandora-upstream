package service

import (
	"bytes"
	"encoding/base64"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 加落地成员自动开通链路：落地服务器上多出一个内部 SS2022 节点（端口 211 起、同机递增、撤掉后回收），
// 在役、不进池、不出现在后台节点列表；移除成员连链路节点一起撤；链路协议没开通与落地没绑服务器都拒绝。
func TestChainLinkProvisionPG(t *testing.T) {
	e, ctx := newInvEnv(t)

	srvA := e.readyServer(t, ctx, "落地机甲")
	e.enroll(t, ctx, srvA.ID)
	srvB := e.readyServer(t, ctx, "落地机乙")
	e.enroll(t, ctx, srvB.ID)
	srvE := e.readyServer(t, ctx, "入口机")
	entry := e.ssNode(t, ctx, srvE.ID, "入口", 20000)
	l1 := e.ssNode(t, ctx, srvA.ID, "落地1", 20001)
	l2 := e.ssNode(t, ctx, srvB.ID, "落地2", 20002)
	l3 := e.ssNode(t, ctx, srvA.ID, "落地3", 20003)
	l4 := e.ssNode(t, ctx, srvA.ID, "落地4", 20004)

	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("组"), entry.ID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	add := func(landing AdminNode) ChainMember {
		t.Helper()
		m, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: landing.ID})
		if err != nil {
			t.Fatalf("加落地 %s: %v", landing.Name, err)
		}
		return m
	}

	m1 := add(l1)
	if m1.LinkNodeID == nil || m1.LinkPort == nil || *m1.LinkPort != 211 {
		t.Fatalf("第一个链路应在 211：%+v", m1)
	}
	link, err := e.svc.GetAdminNode(ctx, *m1.LinkNodeID)
	if err != nil {
		t.Fatal(err)
	}
	if link.ServingStatus != NodeActive || link.ServerID == nil || *link.ServerID != srvA.ID ||
		link.NodeType == nil || *link.NodeType != "shadowsocks" || nodeInt(link.ServerPort) != 211 || len(link.PoolIDs) != 0 {
		t.Fatalf("链路节点不对：%+v", link)
	}

	// 另一台服务器各自从 211 起，同一台上的第二个递增
	if m2 := add(l2); *m2.LinkPort != 211 {
		t.Fatalf("乙机第一个应是 211：%d", *m2.LinkPort)
	}
	m3 := add(l3)
	if *m3.LinkPort != 212 {
		t.Fatalf("甲机第二个应是 212：%d", *m3.LinkPort)
	}

	// 链路节点不进后台节点列表
	rows, _, err := e.svc.repo.ListNodePage(ctx, repo.NodeListFilter{Search: "链路-", IncludeRetired: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("链路节点不该出现在节点列表：%d 行", len(rows))
	}
	for _, r := range rows {
		if r.ID == *m1.LinkNodeID || r.ID == *m3.LinkNodeID {
			t.Fatalf("链路节点不该出现在节点列表：%+v", r)
		}
	}

	// 移除成员：链路节点一起撤，端口回收
	if err := e.svc.RemoveChainMember(ctx, m1.ID, m1.RowVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GetAdminNode(ctx, *m1.LinkNodeID); err == nil {
		t.Fatal("成员移除后链路节点应已删除")
	}
	if m4 := add(l4); *m4.LinkPort != 211 {
		t.Fatalf("撤掉后 211 应回收：%d", *m4.LinkPort)
	}

	// 删组：剩下的链路节点全撤
	g, err := e.svc.GetChainGroup(ctx, gid)
	if err != nil {
		t.Fatal(err)
	}
	var left []uuid.UUID
	for _, m := range g.Members {
		left = append(left, *m.LinkNodeID)
	}
	if err := e.svc.DeleteChainGroup(ctx, gid, g.RowVersion); err != nil {
		t.Fatal(err)
	}
	for _, id := range left {
		if _, err := e.svc.GetAdminNode(ctx, id); err == nil {
			t.Fatalf("删组后链路节点 %s 应已删除", id)
		}
	}
}

func TestChainLinkRejectsPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.readyServer(t, ctx, "落地机")
	e.enroll(t, ctx, srv.ID)
	entry := e.ssNode(t, ctx, srv.ID, "入口", 20000)
	landing := e.ssNode(t, ctx, srv.ID, "落地", 20001)

	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id, link_protocol) VALUES (?, ?, 'reality') RETURNING id`, e.name("组"), entry.ID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	// Reality 链路暂未开通
	_, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: landing.ID})
	_ = invWantCode(t, err, errs.Conflict)

	// 落地没绑服务器
	if err := e.exec(ctx, `UPDATE chain_groups SET link_protocol = 'ss2022' WHERE id = ?`, gid); err != nil {
		t.Fatal(err)
	}
	unbound, err := e.svc.CreateNode(ctx, NodeInput{Name: e.name("未绑"), NodeType: "shadowsocks", ServerHost: "203.0.113.20", ProtocolConfig: []byte(invSSConfig)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: unbound.ID})
	_ = invWantCode(t, err, errs.ValidationFailed)

	// 失败不留半截：组里没有成员
	g, err := e.svc.GetChainGroup(ctx, gid)
	if err != nil || len(g.Members) != 0 {
		t.Fatalf("失败后组里不该有成员：%+v %v", g.Members, err)
	}
}

// 链路节点的名单只有一个服务账号（uid -1，UUID 由节点 id 派生），不看池与订阅；同池的普通节点不受影响。
func TestRosterChainLinkPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x01}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UsePSKDeriver(keys)

	g := e.dGroup(t, ctx)
	p := e.dPool(t, ctx, PoolActive, g)
	srvE := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	entry := e.dNode(t, ctx, &p, srvE, "active", 25000, "入口")
	srvL := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	landing := e.dNode(t, ctx, &p, srvL, "active", 25001, "落地")
	link := e.dNode(t, ctx, nil, srvL, "active", 211, "链路")
	e.dVersion(t, ctx, nil, nil, p)
	e.dSub(t, ctx, e.dUser(t, ctx, "active", &g), e.dVersion(t, ctx, nil, nil, p), subOpts{})

	gid := e.insertID(t, ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES ('测试组', ?) RETURNING id`, entry)
	e.mustExec(t, ctx, `INSERT INTO chain_members (group_id, code, landing_node_id, link_node_id, link_port) VALUES (?, 1, ?, ?, 211)`, gid, landing, link)

	rosters, err := e.svc.Rosters(ctx, []uuid.UUID{srvL})
	if err != nil {
		t.Fatal(err)
	}
	rl, ok := rosterOf(rosters, srvL, link)
	if !ok {
		t.Fatal("名单里没有链路节点")
	}
	want, _ := chainLinkUserUUID(keys, link)
	if len(rl.Users) != 1 || rl.Users[0].UID != chainLinkUID || rl.Users[0].UUID != want || rl.Users[0].DeviceLimit != 0 || rl.Users[0].SpeedLimitKbps != 0 {
		t.Fatalf("链路名单应只有服务账号：%+v", rl.Users)
	}
	if rl.Version != rosterVersion(rl.Users) {
		t.Fatalf("版本应按账号算：%s", rl.Version)
	}
	// 同机的普通节点照常拿池里的订阅用户，不含服务账号
	rn, _ := rosterOf(rosters, srvL, landing)
	for _, u := range rn.Users {
		if u.UID == chainLinkUID {
			t.Fatalf("服务账号不该进普通节点名单：%+v", rn.Users)
		}
	}
}

// 落地节点退役、落地所在服务器删除：对应成员的链路节点一起撤，成员留在组里、链路置空。
func TestChainLinkReleasedWithLandingPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	srvA := e.readyServer(t, ctx, "落地机甲")
	e.enroll(t, ctx, srvA.ID)
	srvB := e.readyServer(t, ctx, "落地机乙")
	e.enroll(t, ctx, srvB.ID)
	srvE := e.readyServer(t, ctx, "入口机")
	entry := e.ssNode(t, ctx, srvE.ID, "入口", 20000)
	l1 := e.ssNode(t, ctx, srvA.ID, "落地1", 20001)
	l2 := e.ssNode(t, ctx, srvB.ID, "落地2", 20002)

	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("组"), entry.ID).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	m1, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: l1.ID})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := e.svc.AddChainMember(ctx, gid, ChainMemberInput{LandingNodeID: l2.ID})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.retireNodeForTest(ctx, l1.ID, l1.RowVersion, "测试退役"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GetAdminNode(ctx, *m1.LinkNodeID); err == nil {
		t.Fatal("落地退役后链路节点应已删除")
	}
	maint, err := e.svc.SetServerStatus(ctx, srvB.ID, srvB.RowVersion, ServerMaintenance, "测试维护")
	if err != nil {
		t.Fatal(err)
	}
	retired, err := e.svc.SetServerStatus(ctx, srvB.ID, maint.RowVersion, ServerRetired, "测试退役")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteServer(ctx, srvB.ID, retired.RowVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GetAdminNode(ctx, *m2.LinkNodeID); err == nil {
		t.Fatal("落地机删除后链路节点应已删除")
	}
	g, err := e.svc.GetChainGroup(ctx, gid)
	if err != nil || len(g.Members) != 2 {
		t.Fatalf("成员应留在组里：%+v %v", g.Members, err)
	}
	for _, m := range g.Members {
		if m.LinkNodeID != nil || m.LinkPort != nil {
			t.Fatalf("链路应置空：%+v", m)
		}
	}
}

// 节点轮次请探测站测的名字（prod-ops node-round.sh 的 PROBE_NAMES_SQL）要和订阅线路名对得上，否则探测站永远没有样本、
// 轮次缺样暂停（12-13 生产：名下只有「链路-…」节点的落地服务器卡住放量）。链路节点不进订阅，要换成经它的成员线路：
// 成员没起名时用落地的显示名，起了名用成员名；成员停用时没有线路，照旧给链路节点自己的名字（缺样暂停，不当通过）。
// 普通节点取订阅里的写法（显示名优先）。重名要在全部在役节点上判：srvF 不在查询的服务器里，srvD 照样标重名。
func TestRoundProbeNamesMatchSubscriptionPG(t *testing.T) {
	script, err := os.ReadFile("../../../../../.agents/skills/prod-ops/node-round.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)\nPROBE_NAMES_SQL="([^"]*)"`).FindSubmatch(script)
	if m == nil {
		t.Fatal("node-round.sh 里没有 PROBE_NAMES_SQL")
	}

	e, ctx := newDeliveryEnv(t)
	g := e.dGroup(t, ctx)
	p := e.dPool(t, ctx, PoolActive, g)
	srvE := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	entry := e.dNode(t, ctx, &p, srvE, "active", 25000, "入口线")
	srvO := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	e.dNode(t, ctx, &p, srvO, "active", 25001, "普通线")
	gid := e.insertID(t, ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, poolRandName(t, "cg"), entry)
	// 落地服务器上只有链路节点在役（落地节点本身停用，与生产一样）
	landingServer := func(code int, display, member string, enabled bool) (uuid.UUID, uuid.UUID) {
		srv := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
		landing := e.dNode(t, ctx, nil, srv, "disabled", 25100+code, display)
		link := e.dNode(t, ctx, nil, srv, "active", 211, "")
		var name *string
		if member != "" {
			name = &member
		}
		e.mustExec(t, ctx, `INSERT INTO chain_members (group_id, code, landing_node_id, link_node_id, link_port, name, enabled) VALUES (?, ?, ?, ?, 211, ?, ?)`,
			gid, code, landing, link, name, enabled)
		return srv, link
	}
	srvA, _ := landingServer(1, "落地甲显示名", "", true)
	srvB, _ := landingServer(2, "落地乙", "成员乙线", true)
	srvC, linkC := landingServer(3, "落地丙", "", false)
	// 跨服务器重名：成员线路与另一台的普通节点都叫「重名线」，两台都标成重名（缺样暂停，不借对方的样本）
	srvD, _ := landingServer(4, "落地丁", "重名线", true)
	srvF := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	e.dNode(t, ctx, &p, srvF, "active", 25002, "重名线")
	var linkCName string
	if err := e.row(ctx, `SELECT name FROM nodes WHERE id = ?`, linkC).Scan(&linkCName); err != nil {
		t.Fatal(err)
	}

	var raw string
	if err := e.row(ctx, `SELECT coalesce(string_agg(q.server_id::text || chr(9) || q.probe_name, chr(10)), '') FROM (`+
		string(m[1])+` n.server_id IN (?, ?, ?, ?, ?)) q`, srvO, srvA, srvB, srvC, srvD).Scan(&raw); err != nil {
		t.Fatalf("PROBE_NAMES_SQL 跑不了：%v", err)
	}
	got := map[uuid.UUID][]string{}
	for _, l := range strings.Split(raw, "\n") {
		f := strings.Split(l, "\t")
		if len(f) == 2 {
			got[uuid.MustParse(f[0])] = append(got[uuid.MustParse(f[0])], f[1])
		}
	}
	want := map[uuid.UUID][]string{srvO: {"普通线"}, srvA: {"落地甲显示名"}, srvB: {"成员乙线"}, srvC: {linkCName}, srvD: {"[重名]重名线"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("探测名 = %v，应为 %v", got, want)
	}

	// 对照真订阅：前三个名字都是订阅里的线路，停用成员的那个不是
	v := e.dVersion(t, ctx, nil, nil, p)
	nodes, err := e.svc.loadDeliverableNodes(ctx, v, &g)
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]bool{}
	for _, n := range nodes {
		lines[n.Name] = true
	}
	for _, name := range []string{"普通线", "落地甲显示名", "成员乙线"} {
		if !lines[name] {
			t.Fatalf("%q 不在订阅线路里：%v", name, lines)
		}
	}
	if lines[linkCName] || lines["落地丙"] {
		t.Fatalf("停用成员不该有线路：%v", lines)
	}
}

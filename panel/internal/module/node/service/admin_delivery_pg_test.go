package service

// 管理员订阅 = 全部在线节点：名单（Rosters）与线路（DeliverableNodes）都不看套餐绑池与池的用户组；
// 普通用户的结果不变，缓存不串；撤销后立刻回收。夹具同 seedDeliveryFixture。

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

func TestAdminRosterCoversAllPoolsPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	f := seedDeliveryFixture(t, ctx, e)

	gib := int64(1) << 30
	adminUser := e.dUser(t, ctx, "active", nil)
	// 流量已用尽：普通用户会被移出名单，管理员不会
	admin := e.dSub(t, ctx, adminUser, f.v, subOpts{QuotaLimit: &gib, QuotaConsumed: gib})
	e.admins.set(adminUser, true)
	// 套餐版本配了连接数上限：管理员的订阅同样不套（同限速）
	e.mustExec(t, ctx, `UPDATE plan_versions SET max_conns = 64 WHERE id = ?`, f.v)

	rosters, err := e.svc.Rosters(ctx, []uuid.UUID{f.s1, f.s2, f.s3, f.s4})
	if err != nil {
		t.Fatal(err)
	}
	// n1 p1、n2 p2（限定 gA）、n3 p3（停用的池）、n4 p4（套餐没绑）、n6 排空中的服务器、n8：管理员都在
	for name, n := range map[string]struct{ server, node uuid.UUID }{
		"n1": {f.s1, f.n1}, "n2": {f.s1, f.n2}, "n3": {f.s1, f.n3}, "n4": {f.s1, f.n4},
		"n6": {f.s2, f.n6}, "n8": {f.s3, f.n8},
	} {
		r, ok := rosterOf(rosters, n.server, n.node)
		if !ok {
			t.Fatalf("%s 不在名单里", name)
		}
		u, in := hasUID(r, admin.UID)
		if !in {
			t.Fatalf("管理员应在 %s 的名单里: %v", name, rosterUIDs(r))
		}
		if u.SpeedLimitKbps != 0 || u.DeviceLimit != 0 || u.ConnLimit != 0 || u.UUID != admin.Proxy {
			t.Fatalf("管理员不套用套餐版本的限速、设备数与连接数上限，得 %+v", u)
		}
	}
	// 没有池的节点（n5）没有名单可进
	if r5, _ := rosterOf(rosters, f.s1, f.n5); len(r5.Users) != 0 {
		t.Fatalf("没有池的节点名单应为空: %v", rosterUIDs(r5))
	}

	// 普通用户不变：n4 仍然只有空名单，n2 仍然只有 gA 的人；流量用尽的 uExhausted 仍被移出
	r2, _ := rosterOf(rosters, f.s1, f.n2)
	wantN2 := sortedUIDs(f.uA, f.uOverride, f.uNoQuota, admin)
	if got := rosterUIDs(r2); !slices.Equal(got, wantN2) {
		t.Fatalf("n2 名单 %v，期望 %v", got, wantN2)
	}
	r1, _ := rosterOf(rosters, f.s1, f.n1)
	if _, in := hasUID(r1, f.uExhausted.UID); in {
		t.Fatal("普通用户流量用尽仍应被移出名单")
	}
	r4, _ := rosterOf(rosters, f.s1, f.n4)
	if got := rosterUIDs(r4); !slices.Equal(got, []int64{admin.UID}) {
		t.Fatalf("n4（套餐都没绑）只有管理员: %v", got)
	}
}

func TestAdminRosterRespectsAccountStatusAndExpiryPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	f := seedDeliveryFixture(t, ctx, e)

	banned := e.dUser(t, ctx, "banned", nil)
	bannedSub := e.dSub(t, ctx, banned, f.v, subOpts{})
	e.admins.set(banned, true)
	pastUser := e.dUser(t, ctx, "active", nil)
	pastSub := e.dSub(t, ctx, pastUser, f.v, subOpts{PastEnd: true})
	e.admins.set(pastUser, true)
	expiredUser := e.dUser(t, ctx, "active", nil)
	expiredSub := e.dSub(t, ctx, expiredUser, f.v, subOpts{Expired: true})
	e.admins.set(expiredUser, true)

	rosters, err := e.svc.Rosters(ctx, []uuid.UUID{f.s1})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []uuid.UUID{f.n1, f.n4} {
		r, _ := rosterOf(rosters, f.s1, n)
		for label, s := range map[string]fixtureSub{"停用的管理员账号": bannedSub, "已过期": pastSub, "状态 expired": expiredSub} {
			if _, in := hasUID(r, s.UID); in {
				t.Fatalf("%s 不该在 %s 的名单里", label, f.names[n])
			}
		}
	}
}

func TestAdminDeliverableNodesAllPoolsPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	f := seedDeliveryFixture(t, ctx, e)

	// 草稿服务器（没心跳）上的节点、还没有池的节点都不给管理员
	pDraft := e.dPool(t, ctx, PoolActive)
	e.dNode(t, ctx, &pDraft, f.s4, "active", 22001, "n-draft")

	nodes, err := e.svc.DeliverableNodes(ctx, subsvc.NodeQuery{PlanVersionID: f.v, UserGroupID: &f.gB, Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	got := lineNames(nodes)
	slices.Sort(got)
	// n1、n2（限定 gA 的池也给）、n3（停用的池）、n4（套餐没绑）；n5 没池、n6 排空中的服务器、n7 停用、n8 心跳超时被新鲜层挡掉、n-draft 草稿服务器
	if want := []string{"n1", "n2", "n3", "n4"}; !slices.Equal(got, want) {
		t.Fatalf("管理员线路 %v，期望 %v", got, want)
	}
}

// 管理员的全节点列表不能被缓存给同版本、同用户组的普通用户，反过来也一样（缓存键带管理员标记）。
func TestAdminDeliveryCacheDoesNotLeakPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	f := seedDeliveryFixture(t, ctx, e)

	normal := subsvc.NodeQuery{PlanVersionID: f.v, UserGroupID: &f.gA}
	admin := normal
	admin.Admin = true
	names := func(q subsvc.NodeQuery) []string {
		t.Helper()
		nodes, err := e.svc.DeliverableNodes(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		out := lineNames(nodes)
		slices.Sort(out)
		return out
	}
	wantNormal := []string{"n1", "n2", "n3"}
	wantAdmin := []string{"n1", "n2", "n3", "n4"}

	// 先管理员后普通：普通用户拿不到 n4
	if got := names(admin); !slices.Equal(got, wantAdmin) {
		t.Fatalf("管理员 %v，期望 %v", got, wantAdmin)
	}
	if got := names(normal); !slices.Equal(got, wantNormal) {
		t.Fatalf("管理员之后普通用户 %v，期望 %v（缓存串了）", got, wantNormal)
	}
	// 缓存里都有了，再各取一次仍然各是各的
	if got := names(admin); !slices.Equal(got, wantAdmin) {
		t.Fatalf("管理员命中缓存 %v，期望 %v", got, wantAdmin)
	}
	if got := names(normal); !slices.Equal(got, wantNormal) {
		t.Fatalf("普通用户命中缓存 %v，期望 %v", got, wantNormal)
	}

	// 先普通后管理员（新进程等价：清缓存）
	e.svc.lineCache.purge()
	if got := names(normal); !slices.Equal(got, wantNormal) {
		t.Fatalf("清缓存后普通用户 %v，期望 %v", got, wantNormal)
	}
	if got := names(admin); !slices.Equal(got, wantAdmin) {
		t.Fatalf("普通用户之后管理员 %v，期望 %v（缓存串了）", got, wantAdmin)
	}
}

// 名单与线路对管理员同口径：名单里有他 ⇔ 线路里有这个节点（节点侧条件相同的节点上比）。
func TestAdminRosterAndLinesAgreePG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	f := seedDeliveryFixture(t, ctx, e)
	adminUser := e.dUser(t, ctx, "active", &f.gB)
	admin := e.dSub(t, ctx, adminUser, f.v, subOpts{})
	e.admins.set(adminUser, true)

	rosters, err := e.svc.Rosters(ctx, []uuid.UUID{f.s1})
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := e.svc.DeliverableNodes(ctx, subsvc.NodeQuery{
		SubscriptionID: admin.ID, UserID: adminUser, PlanVersionID: f.v, UserGroupID: &f.gB, Admin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := lineNames(nodes)
	for _, n := range []uuid.UUID{f.n1, f.n2, f.n3, f.n4, f.n5, f.n7} {
		r, _ := rosterOf(rosters, f.s1, n)
		_, inRoster := hasUID(r, admin.UID)
		if inLines := slices.Contains(lines, f.names[n]); inRoster != inLines {
			t.Fatalf("管理员在节点 %s：名单 %v、线路 %v 不一致", f.names[n], inRoster, inLines)
		}
	}
}

// 撤销后名单立刻回到只看套餐：管理员标记由 subscription 每次现取，不留副本。
func TestAdminRevokeShrinksRosterPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	f := seedDeliveryFixture(t, ctx, e)
	adminUser := e.dUser(t, ctx, "active", nil)
	admin := e.dSub(t, ctx, adminUser, f.v, subOpts{})

	n4Has := func() bool {
		t.Helper()
		rosters, err := e.svc.Rosters(ctx, []uuid.UUID{f.s1})
		if err != nil {
			t.Fatal(err)
		}
		r, _ := rosterOf(rosters, f.s1, f.n4)
		_, in := hasUID(r, admin.UID)
		return in
	}
	if n4Has() {
		t.Fatal("还不是管理员时不该进套餐没绑的池 p4")
	}
	e.admins.set(adminUser, true)
	if !n4Has() {
		t.Fatal("授予后应进 p4 的名单")
	}
	e.admins.set(adminUser, false)
	if n4Has() {
		t.Fatal("撤销后应立刻移出 p4 的名单")
	}
	// 撤销后仍是有效订阅：套餐绑的池里照常在
	rosters, err := e.svc.Rosters(ctx, []uuid.UUID{f.s1})
	if err != nil {
		t.Fatal(err)
	}
	r1, _ := rosterOf(rosters, f.s1, f.n1)
	if _, in := hasUID(r1, admin.UID); !in {
		t.Fatal("撤销后套餐绑的池 p1 里仍应有他")
	}
}

package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// addToPool 把节点再挂进一个池（dNode 只挂一个池）。
func (e *deliveryEnv) addToPool(t *testing.T, ctx context.Context, node, pool uuid.UUID) {
	t.Helper()
	e.mustExec(t, ctx, `INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)`, node, pool)
}

// TestMultiPoolDeliveryPG：节点可同时属于多个权限组——线路里只出一次，池的用户组限定只看「套餐绑的、节点也在的」那些池，
// 名单是这些池名单的并集。
func TestMultiPoolDeliveryPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	gA, gB := e.dGroup(t, ctx), e.dGroup(t, ctx)
	p1 := e.dPool(t, ctx, PoolActive)     // 不限组
	p2 := e.dPool(t, ctx, PoolActive, gA) // 仅限 gA
	p3 := e.dPool(t, ctx, PoolActive, gB) // 仅限 gB
	srv := e.dServer(t, ctx, "ready", ptrDur(time.Minute))

	nM := e.dNode(t, ctx, &p1, srv, "active", 21001, "nM") // p1 + p2
	e.addToPool(t, ctx, nM, p2)
	nR := e.dNode(t, ctx, &p2, srv, "active", 21002, "nR") // p2 + p3
	e.addToPool(t, ctx, nR, p3)
	nX := e.dNode(t, ctx, &p1, srv, "active", 21003, "nX") // 只在 p1

	vBoth := e.dVersion(t, ctx, nil, nil, p1, p2)
	vP2 := e.dVersion(t, ctx, nil, nil, p2)
	vP1 := e.dVersion(t, ctx, nil, nil, p1)

	gib := int64(1) << 30
	q := subOpts{QuotaLimit: &gib}
	userA := e.dUser(t, ctx, "active", &gA)
	subA := e.dSub(t, ctx, userA, vBoth, q)
	userC := e.dUser(t, ctx, "active", &gB)
	subC := e.dSub(t, ctx, userC, vBoth, q)
	userB := e.dUser(t, ctx, "active", &gB)
	subB := e.dSub(t, ctx, userB, vP2, q)
	userD := e.dUser(t, ctx, "active", &gB)
	subD := e.dSub(t, ctx, userD, vP1, q)
	userE := e.dUser(t, ctx, "active", &gA)
	subE := e.dSub(t, ctx, userE, vP2, q)

	lines := func(user uuid.UUID, sub fixtureSub, v uuid.UUID, g uuid.UUID) []string {
		nodes, err := e.svc.DeliverableNodes(ctx, subsvc.NodeQuery{SubscriptionID: sub.ID, UserID: user, PlanVersionID: v, UserGroupID: &g})
		if err != nil {
			t.Fatal(err)
		}
		got := lineNames(nodes)
		slices.Sort(got)
		return got
	}
	cases := []struct {
		name string
		got  []string
		want []string
	}{
		// gA 用户、套餐绑 p1+p2：nM 同属两个所取的池，也只出一次；nR 经 p2（限 gA）放行
		{"gA 绑 p1+p2", lines(userA, subA, vBoth, gA), []string{"nM", "nR", "nX"}},
		// gB 用户、同一套餐：nM 经不限组的 p1 放行；nR 只在 p2 命中（限 gA）所以没有
		{"gB 绑 p1+p2", lines(userC, subC, vBoth, gB), []string{"nM", "nX"}},
		// gB 用户、套餐只绑 p2：p2 限 gA，nM 与 nR 都不放行
		{"gB 绑 p2", lines(userB, subB, vP2, gB), []string{}},
		// 套餐只绑 p1：只看 p1 的节点
		{"gB 绑 p1", lines(userD, subD, vP1, gB), []string{"nM", "nX"}},
	}
	for _, c := range cases {
		if !slices.Equal(c.got, c.want) {
			t.Fatalf("%s：线路 %v，期望 %v", c.name, c.got, c.want)
		}
	}

	// 名单：nM 在 p1、p2 两个池，名单是两个池名单的并集且每个订阅只出一次；
	// 用户 A、C（绑 p1+p2）、D（只绑 p1）经 p1，用户 B（绑 p2、组 gB 不放行）不在，用户 E（绑 p2、组 gA）经 p2
	rosters, err := e.svc.Rosters(ctx, []uuid.UUID{srv})
	if err != nil {
		t.Fatal(err)
	}
	rM, ok := rosterOf(rosters, srv, nM)
	if !ok {
		t.Fatal("nM 没有名单")
	}
	if got, want := rosterUIDs(rM), sortedUIDs(subA, subC, subD, subE); !slices.Equal(got, want) {
		t.Fatalf("nM 名单 %v，期望 %v", got, want)
	}
	rR, _ := rosterOf(rosters, srv, nR)
	if got, want := rosterUIDs(rR), sortedUIDs(subA, subE); !slices.Equal(got, want) {
		t.Fatalf("nR 名单 %v，期望 %v", got, want)
	}
	rX, _ := rosterOf(rosters, srv, nX)
	if got, want := rosterUIDs(rX), sortedUIDs(subA, subC, subD); !slices.Equal(got, want) {
		t.Fatalf("nX 名单 %v，期望 %v", got, want)
	}
}

package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// TestGrantDeliveryPG：独立节点授权（表属 subscription，这里直接插行）进订阅线路与名单——只给授权绑的那一份，
// 排在套餐线路最前；收回、到期、没绑订阅的都不放行；节点不在任何池里也照样进名单。
func TestGrantDeliveryPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	p1 := e.dPool(t, ctx, PoolActive)
	srv := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	_ = e.dNode(t, ctx, &p1, srv, "active", 21001, "plan-node")
	nOwn := e.dNode(t, ctx, nil, srv, "active", 21002, "own-node")
	v := e.dVersion(t, ctx, nil, nil, p1)

	uA := e.dUser(t, ctx, "active", nil)
	subA1 := e.dSub(t, ctx, uA, v, subOpts{})
	subA2 := e.dSub(t, ctx, uA, v, subOpts{})
	uB := e.dUser(t, ctx, "active", nil)
	subB := e.dSub(t, ctx, uB, v, subOpts{})

	grant := func(user uuid.UUID, sub *uuid.UUID, expires string) uuid.UUID {
		t.Helper()
		return e.insertID(t, ctx, `INSERT INTO node_grants (node_id, user_id, subscription_id, source, status, expires_at)
			VALUES (?, ?, ?, 'admin', 'active', `+expires+`) RETURNING id`, nOwn, user, sub)
	}
	lines := func(user uuid.UUID, sub fixtureSub) []string {
		t.Helper()
		nodes, err := e.svc.DeliverableNodes(ctx, subsvc.NodeQuery{SubscriptionID: sub.ID, UserID: user, PlanVersionID: v})
		if err != nil {
			t.Fatal(err)
		}
		return lineNames(nodes)
	}
	inRoster := func(sub fixtureSub) bool {
		t.Helper()
		rs, err := e.svc.Rosters(ctx, []uuid.UUID{srv})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := rosterOf(rs, srv, nOwn)
		if !ok {
			t.Fatal("名单里应有 own-node 这个节点")
		}
		_, has := hasUID(r, sub.UID)
		return has
	}

	if got := lines(uA, subA1); !slices.Equal(got, []string{"plan-node"}) || inRoster(subA1) {
		t.Fatalf("授权前线路 %v", got)
	}

	// 绑在 A 的第一份：只有这一份有，并排在最前；第二份、B 都没有
	gA := grant(uA, &subA1.ID, "NULL")
	if got := lines(uA, subA1); !slices.Equal(got, []string{"own-node", "plan-node"}) {
		t.Fatalf("授权后 A1 线路 %v（独立节点应排最前）", got)
	}
	if got := lines(uA, subA2); !slices.Equal(got, []string{"plan-node"}) {
		t.Fatalf("A2 不该有 own-node：%v", got)
	}
	if !inRoster(subA1) || inRoster(subA2) || inRoster(subB) {
		t.Fatal("名单应只放行 A1")
	}

	// 没绑订阅的授权不服务
	_ = grant(uB, nil, "NULL")
	if inRoster(subB) || slices.Contains(lines(uB, subB), "own-node") {
		t.Fatal("没绑订阅的授权不该放行")
	}

	// 收回：立刻消失
	e.mustExec(t, ctx, `UPDATE node_grants SET status = 'revoked', revoked_at = now() WHERE id = ?`, gA)
	if inRoster(subA1) || slices.Contains(lines(uA, subA1), "own-node") {
		t.Fatal("收回后不该放行")
	}

	// 到期但还没翻状态：同样不放行
	_ = grant(uA, &subA2.ID, "now() - interval '1 minute'")
	if inRoster(subA2) || slices.Contains(lines(uA, subA2), "own-node") {
		t.Fatal("到期的授权不该放行")
	}
}

// TestGrantDeliveryWithoutPort：没装配授权端口时当没有授权（只少并上独立节点，不多放行）。
func TestGrantDeliveryWithoutPort(t *testing.T) {
	s := &Service{now: time.Now}
	ids, err := s.activeGrantNodeIDs(context.Background(), uuid.New())
	if err != nil || len(ids) != 0 {
		t.Fatalf("线路 %v %v", ids, err)
	}
	m, err := s.activeGrantsByNodes(context.Background(), []uuid.UUID{uuid.New()})
	if err != nil || len(m) != 0 {
		t.Fatalf("名单 %v %v", m, err)
	}
}

// TestPlanPoolAdmitsMatchesRosterPG：PlanPoolAdmits（扣量判独立节点授权的尾量用）与名单按池放行逐例一致：节点在套餐绑的池里、
// 池限用户组放行与不放行、节点在别的池或不在任何池、账号封禁、管理员进节点所在的每一个池（不在任何池的节点仍不进）。
func TestPlanPoolAdmitsMatchesRosterPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)
	g := e.dGroup(t, ctx)
	pOpen := e.dPool(t, ctx, PoolActive)
	pOther := e.dPool(t, ctx, PoolActive)
	pGroup := e.dPool(t, ctx, PoolActive, g)
	srv := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	nOpen := e.dNode(t, ctx, &pOpen, srv, "active", 22001, "open")
	nOther := e.dNode(t, ctx, &pOther, srv, "active", 22002, "other")
	nGroup := e.dNode(t, ctx, &pGroup, srv, "active", 22003, "group")
	nNone := e.dNode(t, ctx, nil, srv, "active", 22004, "none")
	vOpen := e.dVersion(t, ctx, nil, nil, pOpen)
	vGroup := e.dVersion(t, ctx, nil, nil, pGroup)

	uPlain := e.dUser(t, ctx, "active", nil)
	uInGroup := e.dUser(t, ctx, "active", &g)
	uBanned := e.dUser(t, ctx, "banned", nil)
	uAdmin := e.dUser(t, ctx, "active", nil)
	e.admins.set(uAdmin, true)
	type sub struct {
		user, version uuid.UUID
		admin         bool
		f             fixtureSub
	}
	subs := []*sub{{user: uPlain, version: vOpen}, {user: uPlain, version: vGroup}, {user: uInGroup, version: vGroup},
		{user: uBanned, version: vOpen}, {user: uAdmin, version: vOpen, admin: true}}
	for _, s := range subs {
		s.f = e.dSub(t, ctx, s.user, s.version, subOpts{})
	}
	rs, err := e.svc.Rosters(ctx, []uuid.UUID{srv})
	if err != nil {
		t.Fatal(err)
	}
	nodes := []uuid.UUID{nOpen, nOther, nGroup, nNone}
	var qs []subsvc.PlanPoolQuery
	var want []bool
	for _, s := range subs {
		for _, n := range nodes {
			qs = append(qs, subsvc.PlanPoolQuery{NodeID: n, UserID: s.user, PlanVersionID: s.version, Admin: s.admin})
			r, ok := rosterOf(rs, srv, n)
			if !ok {
				t.Fatalf("名单里应有节点 %v", n)
			}
			_, has := hasUID(r, s.f.UID)
			want = append(want, has)
		}
	}
	got, err := e.svc.PlanPoolAdmits(ctx, qs)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("与名单不一致：\n得 %v\n应 %v", got, want)
	}
	// 自核期望本身：普通账号只在 open，限组池只放组内的，封禁的哪儿都不进，管理员进有池的三个
	wantHand := []bool{
		true, false, false, false, // uPlain / vOpen
		false, false, false, false, // uPlain / vGroup（不在组里）
		false, false, true, false, // uInGroup / vGroup
		false, false, false, false, // 封禁
		true, true, true, false, // 管理员
	}
	if !slices.Equal(want, wantHand) {
		t.Fatalf("名单本身与手算不一致：%v", want)
	}
}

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

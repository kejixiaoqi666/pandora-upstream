package service

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// fakeGrantNodes 代替 node 实现 GrantNodes：节点名单、名单纪元推了几次。能绑哪些套餐读 catalog 的商品表（用 sellNode 插商品）。
type fakeGrantNodes struct {
	mu      sync.Mutex
	names   map[uuid.UUID]string // 没删除的节点
	deleted map[uuid.UUID]string // 已删除的节点（只在 GrantNodeNames 里出现）
	marks   int
	bumps   int
	// inPool 是在套餐池里的节点（PlanPoolAdmits 对它回真，不看订阅；真的判断在 node 的 TestPlanPoolAdmitsMatchesRosterPG）
	inPool map[uuid.UUID]bool
	// poolAsks 是 PlanPoolAdmits 被问过的次数
	poolAsks int
}

func (f *fakeGrantNodes) GrantNodeNames(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	for _, id := range ids {
		if n, ok := f.names[id]; ok {
			out[id] = n
		} else if n, ok := f.deleted[id]; ok {
			out[id] = n
		}
	}
	return out, nil
}

func (f *fakeGrantNodes) GrantNode(_ context.Context, id uuid.UUID) (string, bool, error) {
	n, ok := f.names[id]
	return n, ok, nil
}

func (f *fakeGrantNodes) MarkUsersChanged(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.marks++
}

func (f *fakeGrantNodes) BumpUsersEpoch(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bumps++
	return nil
}

func (f *fakeGrantNodes) PlanPoolAdmits(_ context.Context, qs []PlanPoolQuery) ([]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.poolAsks++
	out := make([]bool, len(qs))
	for i, q := range qs {
		out[i] = f.inPool[q.NodeID]
	}
	return out, nil
}

// grantNode 插一个节点（node_grants.node_id 有外键）并登记进假端口。
func grantNode(t *testing.T, e *env, ctx context.Context, gn *fakeGrantNodes, name string) uuid.UUID {
	t.Helper()
	var server, node uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name, status) VALUES (?, 'draft') RETURNING id`, "srv-"+randHex(8)).Scan(&server); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO nodes (name, server_id) VALUES (?, ?) RETURNING id`, name+"-"+randHex(6), server).Scan(&node); err != nil {
		t.Fatal(err)
	}
	gn.names[node] = name
	return node
}

// sellNode 给节点挂一个所属套餐的商品（node_products 属 catalog）：节点从此只能放进这些套餐的订阅。
func sellNode(t *testing.T, e *env, ctx context.Context, node, plan uuid.UUID) {
	t.Helper()
	e.exec(t, ctx, `INSERT INTO node_products (node_id, plan_id, name) VALUES (?, ?, '商品')`, node, plan)
}

func grantCode(err error) errs.Code {
	if e := errs.As(err); e != nil {
		return e.Code
	}
	return ""
}

func newGrantEnv(t *testing.T) (*env, context.Context, *fakeGrantNodes) {
	t.Helper()
	e := newEnv(t)
	gn := &fakeGrantNodes{names: map[uuid.UUID]string{}, deleted: map[uuid.UUID]string{}}
	e.svc.UseGrantNodes(gn)
	return e, e.txCtx(), gn
}

// TestNodeGrantAdminPG：后台授权、改、收回、到期的整条链路与有效集合（名单、线路读的那两个口）。
func TestNodeGrantAdminPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx)
	uA, uB, uC := newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx)
	subA := provision(t, e, ctx, uA, plan, ver, "")
	subB := provision(t, e, ctx, uB, plan, ver, "")
	node := grantNode(t, e, ctx, gn, "own-node")
	admin := adminCtx(ctx, newUser(t, e, ctx))

	g, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: uA, Note: " 测试 "})
	if err != nil {
		t.Fatal(err)
	}
	if !g.Effective || g.Status != NodeGrantActive || g.Note != "测试" || g.NodeName != "own-node" || g.Source != NodeGrantSourceAdmin ||
		g.UserEmail == "" || g.SubscriptionID == nil || *g.SubscriptionID != subA.ID || g.CreatedBy == nil {
		t.Fatalf("授权结果 %+v", g)
	}
	if gn.marks != 1 {
		t.Fatalf("授权应推一次名单纪元，得 %d", gn.marks)
	}
	if ids, _ := e.svc.ActiveGrantNodeIDs(ctx, subA.ID, time.Now()); !slices.Equal(ids, []uuid.UUID{node}) {
		t.Fatalf("A 的有效授权节点 %v", ids)
	}
	gB, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: uB})
	if err != nil {
		t.Fatal(err)
	}
	byNode, _ := e.svc.ActiveGrantsByNodes(ctx, []uuid.UUID{node}, time.Now())
	if len(byNode[node]) != 2 || !slices.Contains(byNode[node], subA.ID) || !slices.Contains(byNode[node], subB.ID) {
		t.Fatalf("按节点的有效授权 %v", byNode)
	}

	// 参数校验：过去的到期时间、不存在的用户、不存在的节点
	past := time.Now().Add(-time.Hour)
	if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: uC, ExpiresAt: &past}); grantCode(err) != errs.ValidationFailed {
		t.Fatalf("过去的到期时间应 422，得 %v", err)
	}
	if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: uuid.New()}); grantCode(err) != errs.ValidationFailed {
		t.Fatalf("不存在的用户应 422，得 %v", err)
	}
	if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: uuid.New(), UserID: uC}); grantCode(err) != errs.NotFound {
		t.Fatalf("不存在的节点应 404，得 %v", err)
	}
	// 没有订阅的 C 授权成功，但没绑任何一份（不服务）
	if gC, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: uC}); err != nil || gC.SubscriptionID != nil {
		t.Fatalf("C 授权 %+v %v", gC, err)
	}

	// 列表：已删除节点的名字照样显示
	if list, err := e.svc.ListUserNodeGrants(ctx, uA); err != nil || len(list) != 1 || list[0].NodeName != "own-node" {
		t.Fatalf("按用户列 %+v %v", list, err)
	}
	if list, err := e.svc.ListNodeGrants(ctx, node); err != nil || len(list) != 3 {
		t.Fatalf("按节点列 %+v %v", list, err)
	}
	if _, err := e.svc.ListNodeGrants(ctx, uuid.New()); grantCode(err) != errs.NotFound {
		t.Fatalf("不存在的节点应 404，得 %v", err)
	}

	// 改到期：改成未来；改成过去被拒；同时给两样被拒；清掉
	future := time.Now().Add(48 * time.Hour)
	if u, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{ExpiresAt: &future}); err != nil || u.ExpiresAt == nil {
		t.Fatalf("改到期 %+v %v", u, err)
	}
	if _, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{ExpiresAt: &past}); grantCode(err) != errs.ValidationFailed {
		t.Fatalf("改成过去应 422，得 %v", err)
	}
	if _, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{ExpiresAt: &future, ClearExpiry: true}); grantCode(err) != errs.ValidationFailed {
		t.Fatalf("到期与长期有效同时给应 422，得 %v", err)
	}
	if u, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{ClearExpiry: true}); err != nil || u.ExpiresAt != nil {
		t.Fatalf("清到期 %+v %v", u, err)
	}

	// 收回：有效集合立刻没有；再收回、收回后再改都回冲突；之后能重新授权
	if err := e.svc.RevokeNodeGrant(admin, g.ID); err != nil {
		t.Fatal(err)
	}
	if ids, _ := e.svc.ActiveGrantNodeIDs(ctx, subA.ID, time.Now()); len(ids) != 0 {
		t.Fatalf("收回后 A 不该有：%v", ids)
	}
	if err := e.svc.RevokeNodeGrant(admin, g.ID); grantCode(err) != errs.Conflict {
		t.Fatalf("重复收回应 409，得 %v", err)
	}
	if _, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{ClearExpiry: true}); grantCode(err) != errs.Conflict {
		t.Fatalf("已收回的不能改，得 %v", err)
	}
	if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: uA}); err != nil {
		t.Fatalf("收回后重新授权: %v", err)
	}

	// 到期：有效集合立刻不算；周期任务翻成 expired、推一次纪元；再跑无事可做
	e.exec(t, ctx, `UPDATE node_grants SET expires_at = now() - interval '1 minute' WHERE id = ?`, gB.ID)
	if ids, _ := e.svc.ActiveGrantNodeIDs(ctx, subB.ID, time.Now()); len(ids) != 0 {
		t.Fatalf("到期后 B 不该有：%v", ids)
	}
	if n, err := e.svc.ExpireNodeGrants(ctx); err != nil || n != 1 || gn.bumps != 1 {
		t.Fatalf("到期任务翻了 %d 条、推纪元 %d 次: %v", n, gn.bumps, err)
	}
	if n, _ := e.svc.ExpireNodeGrants(ctx); n != 0 || gn.bumps != 1 {
		t.Fatalf("再跑应无事可做，得 %d 条、%d 次", n, gn.bumps)
	}
	if list, _ := e.svc.ListUserNodeGrants(ctx, uB); len(list) != 1 || list[0].Status != NodeGrantExpired || list[0].Effective {
		t.Fatalf("到期后状态 %+v", list)
	}

	// 审计代号沿用 node.grant_*
	for action, want := range map[string]int{"node.grant_create": 2, "node.grant_update": 2, "node.grant_revoke": 1} {
		if n := countRows(t, e, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_type = 'user' AND resource_id = ?`, action, uA); n != want {
			t.Fatalf("审计 %s：得 %d 条，期望 %d", action, n, want)
		}
	}

	// 同一用户同一节点已有有效授权时不能重复授权（放最后：唯一约束冲突会让测试事务中止）
	if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: uA}); grantCode(err) != errs.Conflict {
		t.Fatalf("重复授权应 409，得 %v", err)
	}
}

// TestNodeGrantBindPG：独立节点只放进一份订阅；用户改放后跟着换；放别人的被拒，一次性的也能放（用户 2026-12-02 定）；
// 放的那份停用后显示暂停，不自动换。
func TestNodeGrantBindPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx)
	oncePlan, onceVer := newOneTimePlan(t, e, ctx)
	u, other := newUser(t, e, ctx), newUser(t, e, ctx)
	sub1 := provision(t, e, ctx, u, plan, ver, "")
	sub2 := provision(t, e, ctx, u, plan, ver, "")
	once := provision(t, e, ctx, u, oncePlan, onceVer, "")
	subOther := provision(t, e, ctx, other, plan, ver, "")
	// sub1 到期最晚：没指定时缺省放它
	e.exec(t, ctx, `UPDATE subscriptions SET current_period_end = current_period_end + interval '30 days' WHERE id = ?`, sub1.ID)
	node := grantNode(t, e, ctx, gn, "own-node")
	admin := adminCtx(ctx, newUser(t, e, ctx))

	g, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: u})
	if err != nil {
		t.Fatal(err)
	}
	if g.SubscriptionID == nil || *g.SubscriptionID != sub1.ID {
		t.Fatalf("缺省应放到期最晚的那份，得 %v", g.SubscriptionID)
	}

	// 我的独立节点：在用，能改放到 sub2 与一次性的那份
	mine, err := e.svc.MyNodeGrants(ctx, u)
	if err != nil || len(mine) != 1 {
		t.Fatalf("我的独立节点 %+v %v", mine, err)
	}
	targets := slices.Clone(mine[0].BindTargets)
	want := []uuid.UUID{sub2.ID, once.ID}
	slices.SortFunc(targets, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	slices.SortFunc(want, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	if mine[0].State != MyNodeGrantActive || !mine[0].CanRebind || !slices.Equal(targets, want) || mine[0].NodeName != "own-node" {
		t.Fatalf("在用、可改放到 sub2 与一次性的那份：%+v", mine[0])
	}

	// 改放：别人的、不存在的都被拒；别人改不了我的
	for _, bad := range []uuid.UUID{subOther.ID, uuid.New()} {
		if err := e.svc.BindMyNodeGrant(ctx, u, g.ID, bad); grantCode(err) != errs.ValidationFailed {
			t.Fatalf("放到 %v 应 422，得 %v", bad, err)
		}
	}
	if err := e.svc.BindMyNodeGrant(ctx, other, g.ID, subOther.ID); grantCode(err) != errs.NotFound {
		t.Fatalf("别人的授权应 404，得 %v", err)
	}
	marks := gn.marks
	if err := e.svc.BindMyNodeGrant(ctx, u, g.ID, sub2.ID); err != nil {
		t.Fatal(err)
	}
	if gn.marks != marks+1 {
		t.Fatal("改放应推名单纪元")
	}
	if ids, _ := e.svc.ActiveGrantNodeIDs(ctx, sub2.ID, time.Now()); !slices.Equal(ids, []uuid.UUID{node}) {
		t.Fatalf("改放后应在 sub2：%v", ids)
	}
	if ids, _ := e.svc.ActiveGrantNodeIDs(ctx, sub1.ID, time.Now()); len(ids) != 0 {
		t.Fatalf("改放后不该在 sub1：%v", ids)
	}
	if err := e.svc.BindMyNodeGrant(ctx, u, g.ID, sub2.ID); err != nil || gn.marks != marks+1 {
		t.Fatalf("重复改放到同一份不报错、不推纪元：%v %d", err, gn.marks)
	}

	// 节点只挂在别的套餐的商品下：这个套餐的订阅都不能放
	otherPlan, _ := newPlan(t, e, ctx)
	sellNode(t, e, ctx, node, otherPlan)
	if err := e.svc.BindMyNodeGrant(ctx, u, g.ID, sub1.ID); grantCode(err) != errs.ValidationFailed {
		t.Fatalf("跨套餐应 422，得 %v", err)
	}
	// 再挂一个这个套餐的商品：这个套餐的订阅又能放了
	sellNode(t, e, ctx, node, plan)

	// sub2 停用（续费窗口已关）：节点照常可用（买了独立节点，订阅关窗不影响它，第 97 项），也不自动换到 sub1
	endSub(t, e, ctx, sub2.ID)
	mine, _ = e.svc.MyNodeGrants(ctx, u)
	if mine[0].State != MyNodeGrantActive || mine[0].SubscriptionID == nil || *mine[0].SubscriptionID != sub2.ID {
		t.Fatalf("放的那份停用后仍应可用且不换：%+v", mine[0])
	}

	// 后台改放：别人的那份、已停用的那份被拒；放到 sub1 成功；放到已在的那份原样返回
	if _, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{SubscriptionID: &subOther.ID}); grantCode(err) != errs.ValidationFailed {
		t.Fatalf("后台放到别人的那份应 422，得 %v", err)
	}
	if out, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{SubscriptionID: &sub1.ID}); err != nil || out.SubscriptionID == nil || *out.SubscriptionID != sub1.ID {
		t.Fatalf("后台改放 %+v %v", out, err)
	}
	if _, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{SubscriptionID: &sub2.ID}); grantCode(err) != errs.ValidationFailed {
		t.Fatalf("后台放到已停用的那份应 422，得 %v", err)
	}
	if out, err := e.svc.UpdateNodeGrant(admin, g.ID, NodeGrantPatch{SubscriptionID: &sub1.ID}); err != nil || *out.SubscriptionID != sub1.ID {
		t.Fatalf("后台放到已在的那份应原样返回 %+v %v", out, err)
	}

	// 到期的授权不能改放
	e.exec(t, ctx, `UPDATE node_grants SET expires_at = now() - interval '1 minute' WHERE id = ?`, g.ID)
	if err := e.svc.BindMyNodeGrant(ctx, u, g.ID, sub1.ID); grantCode(err) != errs.Conflict {
		t.Fatalf("到期的授权改放应 409，得 %v", err)
	}
}

// TestNodePurchaseGrantPG：下单落点、持有情况与付款后的履约（新建、顺延、长期有效不动、过期未翻状态的先收口）。
// TestGrantOnlyServingPG：订阅已过期但绑着有效独立节点授权时，名单来源仍带它（GrantOnly）；授权收回后就没了；
// 生效中的订阅不带 GrantOnly。
func TestGrantOnlyServingPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx)
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	node := grantNode(t, e, ctx, gn, "own-node")
	admin := adminCtx(ctx, newUser(t, e, ctx))
	g, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: u})
	if err != nil {
		t.Fatal(err)
	}
	find := func() (ServingSubscription, bool) {
		rows, err := e.svc.ServingSubscriptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ID == sub.ID {
				return r, true
			}
		}
		return ServingSubscription{}, false
	}
	if r, ok := find(); !ok || r.GrantOnly {
		t.Fatalf("生效中的订阅应在名单且不带 GrantOnly：%+v %v", r, ok)
	}
	e.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '31 days', current_period_end = now() - interval '1 day' WHERE id = ?`, sub.ID)
	if r, ok := find(); !ok || !r.GrantOnly {
		t.Fatalf("过期但绑着有效授权的订阅应以 GrantOnly 在名单：%+v %v", r, ok)
	}
	if err := e.svc.RevokeNodeGrant(admin, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := find(); ok {
		t.Fatal("授权收回后过期订阅不应再在名单")
	}
}

func TestNodePurchaseGrantPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx)
	oncePlan, onceVer := newOneTimePlan(t, e, ctx)
	u, onlyOnce := newUser(t, e, ctx), newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	_ = provision(t, e, ctx, onlyOnce, oncePlan, onceVer, "")
	node := grantNode(t, e, ctx, gn, "shop-node")
	sellNode(t, e, ctx, node, plan)

	// 下单落点：缺省取合格那份；指定别的套餐的商品不行；只有一次性套餐的回 409
	if got, err := e.svc.NodeBindTarget(ctx, u, node, &plan, nil); err != nil || got != sub.ID {
		t.Fatalf("缺省落点 %v %v", got, err)
	}
	otherPlan := uuid.New()
	if _, err := e.svc.NodeBindTarget(ctx, u, node, &otherPlan, &sub.ID); grantCode(err) != errs.ValidationFailed {
		t.Fatalf("指定的那份与商品套餐不符应 422，得 %v", err)
	}
	if _, err := e.svc.NodeBindTarget(ctx, onlyOnce, node, nil, nil); err != ErrNodeNeedsTimedPlan {
		t.Fatalf("只有一次性套餐应回 ErrNodeNeedsTimedPlan，得 %v", err)
	}

	order := newOrder(t, e, ctx, u, "new", nil)
	paid := time.Now().UTC().Truncate(time.Second)
	buy := NodePurchase{UserID: u, NodeID: node, OrderID: order, OrderNo: "T-1", Interval: "month", IntervalCount: 1, PaidAt: paid, SubscriptionID: &sub.ID}
	seg, did, err := e.svc.ApplyNodePurchase(ctx, buy)
	if err != nil || !did {
		t.Fatal(did, err)
	}
	held, ok, err := e.svc.NodeGrantHolding(ctx, node, u)
	if err != nil || !ok || held.ExpiresAt == nil || held.Source != NodeGrantSourceOrder || held.SubscriptionID == nil || *held.SubscriptionID != sub.ID {
		t.Fatalf("新买后持有 %+v %v %v", held, ok, err)
	}
	first := *held.ExpiresAt
	if !first.Equal(PeriodEndFor(paid, PriceSnapshot{Interval: "month", IntervalCount: 1})) {
		t.Fatalf("到期应是付款时间 + 一个月：%v", first)
	}
	if !seg.Start.Equal(paid) || !seg.End.Equal(first) {
		t.Fatalf("新买的那一段应是 [付款时间, 到期)：%+v", seg)
	}

	// 续费：在原到期日上顺延；同一节点只有一条有效；加上的那一段从原到期日起
	renew, did, err := e.svc.ApplyNodePurchase(ctx, buy)
	if err != nil || !did {
		t.Fatal(did, err)
	}
	if renew.GrantID != seg.GrantID || !renew.Start.Equal(first) || !renew.End.Equal(PeriodEndFor(first, PriceSnapshot{Interval: "month", IntervalCount: 1})) {
		t.Fatalf("续费的那一段应接在原到期日后：%+v", renew)
	}
	all, _ := e.svc.HeldNodeGrants(ctx, u)
	if h := all[node]; h.ExpiresAt == nil || !h.ExpiresAt.Equal(PeriodEndFor(first, PriceSnapshot{Interval: "month", IntervalCount: 1})) || len(all) != 1 {
		t.Fatalf("续费后 %+v", all)
	}

	// 过期未翻状态：持有当没有；再买先收口旧的、新开一条，接着用旧的那份
	e.exec(t, ctx, `UPDATE node_grants SET expires_at = now() - interval '1 minute' WHERE node_id = ? AND user_id = ? AND status = 'active'`, node, u)
	if _, ok, _ := e.svc.NodeGrantHolding(ctx, node, u); ok {
		t.Fatal("过期未翻状态的应当没有")
	}
	buy.SubscriptionID = nil
	if _, _, err := e.svc.ApplyNodePurchase(ctx, buy); err != nil {
		t.Fatal(err)
	}
	held, ok, _ = e.svc.NodeGrantHolding(ctx, node, u)
	if !ok || held.SubscriptionID == nil || *held.SubscriptionID != sub.ID {
		t.Fatalf("过期后再买应接着用旧的那份：%+v %v", held, ok)
	}
	var expired int
	if err := e.row(ctx, `SELECT count(*) FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'expired'`, node, u).Scan(&expired); err != nil || expired != 1 {
		t.Fatalf("旧授权应收口成 expired：%d %v", expired, err)
	}

	// 长期有效的不动
	e.exec(t, ctx, `UPDATE node_grants SET expires_at = NULL WHERE node_id = ? AND user_id = ? AND status = 'active'`, node, u)
	if _, did, err := e.svc.ApplyNodePurchase(ctx, buy); err != nil || did {
		t.Fatalf("长期有效的授权上什么也不该加：%v %v", did, err)
	}
	if held, _, _ := e.svc.NodeGrantHolding(ctx, node, u); held.ExpiresAt != nil {
		t.Fatalf("长期有效的授权不该被改：%+v", held)
	}
}

// 下单时选的那份在付款前被后台终止：履约照建授权（新买）或顺延（续买），但不绑回这份，它不回到名单（grant_only）。
// 终止与履约都锁同一行订阅（lockGrantTarget），这里按先终止、后付款的顺序走一遍。
func TestNodePurchaseAfterTerminatePG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx)
	u := newUser(t, e, ctx)
	actx := adminCtx(ctx, newUser(t, e, ctx))
	sub := provision(t, e, ctx, u, plan, ver, "")
	fresh, renewed := grantNode(t, e, ctx, gn, "buy-after-terminate"), grantNode(t, e, ctx, gn, "renew-after-terminate")
	sellNode(t, e, ctx, fresh, plan)
	sellNode(t, e, ctx, renewed, plan)
	paid := time.Now().UTC().Truncate(time.Second)
	buy := func(node uuid.UUID, no string) NodePurchase {
		return NodePurchase{UserID: u, NodeID: node, OrderID: newOrder(t, e, ctx, u, "new", nil), OrderNo: no,
			Interval: "month", IntervalCount: 1, PaidAt: paid, SubscriptionID: &sub.ID}
	}
	// 续买那个节点先买一次、绑在 sub 上；终止会把它解绑
	if _, _, err := e.svc.ApplyNodePurchase(ctx, buy(renewed, "T-R1")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AdminTerminate(actx, sub.ID, "下单后、付款前终止"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []NodePurchase{buy(fresh, "T-N"), buy(renewed, "T-R2")} {
		if _, _, err := e.svc.ApplyNodePurchase(ctx, p); err != nil {
			t.Fatal(err)
		}
		held, ok, err := e.svc.NodeGrantHolding(ctx, p.NodeID, u)
		if err != nil || !ok || held.ExpiresAt == nil {
			t.Fatalf("%s：授权应照建或顺延 %+v %v %v", p.OrderNo, held, ok, err)
		}
		if held.SubscriptionID != nil {
			t.Fatalf("%s：不该绑回已终止的订阅 %v", p.OrderNo, *held.SubscriptionID)
		}
	}
	list, err := e.svc.ServingSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := servingByID(list)[sub.ID]; ok {
		t.Fatal("已终止的订阅不该因为付款后的节点授权回到名单")
	}
}

// TestGrantBindable：能放的那份要生效中、套餐在节点挂过的商品所属套餐里（没商品或有旧商品不限）；一次性套餐也算（用户 2026-12-02 定）。
func TestGrantBindable(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	live := Summary{PlanKind: catalogsvc.KindSubscription, State: StateLive}
	live.PlanID = a
	once := live
	once.PlanKind = catalogsvc.KindOneTime
	ended := live
	ended.State = StateEnded
	plans := map[uuid.UUID]bool{a: true}
	cases := []struct {
		name string
		sum  Summary
		pl   map[uuid.UUID]bool
		open bool
		want bool
	}{
		{"同套餐", live, plans, false, true},
		{"跨套餐", live, map[uuid.UUID]bool{b: true}, false, false},
		{"不限套餐", live, nil, true, true},
		{"一次性", once, plans, false, true},
		{"一次性跨套餐", once, map[uuid.UUID]bool{b: true}, false, false},
		{"一次性且不限", once, nil, true, true},
		{"已停用", ended, plans, false, false},
	}
	for _, c := range cases {
		if got := grantBindable(c.sum, c.pl, c.open); got != c.want {
			t.Errorf("%s: 得 %v 期望 %v", c.name, got, c.want)
		}
	}
}

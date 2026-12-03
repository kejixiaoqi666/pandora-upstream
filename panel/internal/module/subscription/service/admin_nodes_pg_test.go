package service

// 管理员订阅拿全部在线节点：subscription 一侧把「主人是管理员」带出去（名单与线路各一路）。

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
)

type fakeAdmins struct {
	mu    sync.Mutex
	ids   map[uuid.UUID]bool
	err   error
	calls int
}

func (f *fakeAdmins) AdminIDs(context.Context) ([]uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	out := make([]uuid.UUID, 0, len(f.ids))
	for id := range f.ids {
		out = append(out, id)
	}
	return out, nil
}

// callCount 是读过几次管理员名单。
func (f *fakeAdmins) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeAdmins) set(id uuid.UUID, admin bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ids == nil {
		f.ids = map[uuid.UUID]bool{}
	}
	if admin {
		f.ids[id] = true
	} else {
		delete(f.ids, id)
	}
}

// 名单侧：管理员的订阅带 Admin 标记，流量用尽也不被移出；普通用户用尽仍被移出；管理员的到期照常判。
func TestServingAdminFlagAndQuotaExemptionPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	admins := &fakeAdmins{}
	e.svc.UseAdmins(admins)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})

	adminUser, normalUser, exhaustedUser, adminExpiredUser := newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx)
	adminExhaustedUser := newUser(t, e, ctx)
	admins.set(adminUser, true)
	admins.set(adminExhaustedUser, true)
	admins.set(adminExpiredUser, true)

	subAdmin := provision(t, e, ctx, adminUser, planID, versionID, "")
	subNormal := provision(t, e, ctx, normalUser, planID, versionID, "")
	subExhausted := provision(t, e, ctx, exhaustedUser, planID, versionID, "")
	subAdminExhausted := provision(t, e, ctx, adminExhaustedUser, planID, versionID, "")
	subAdminExpired := provision(t, e, ctx, adminExpiredUser, planID, versionID, "")
	setConsumed(t, e, ctx, subExhausted.ID, MetricTraffic, PeriodCycle, 10*gib)
	setConsumed(t, e, ctx, subAdminExhausted.ID, MetricTraffic, PeriodCycle, 10*gib)
	e.exec(t, ctx, `UPDATE subscriptions SET current_period_start = now() - interval '2 days',
		current_period_end = now() - interval '1 hour' WHERE id = ?`, subAdminExpired.ID)

	list, err := e.svc.ServingSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := servingByID(list)
	for _, c := range []struct {
		name      string
		id        uuid.UUID
		serving   bool
		wantAdmin bool
	}{
		{"管理员", subAdmin.ID, true, true},
		{"普通用户", subNormal.ID, true, false},
		{"普通用户流量用尽", subExhausted.ID, false, false},
		{"管理员流量用尽", subAdminExhausted.ID, true, true},
		{"管理员订阅已过期", subAdminExpired.ID, false, false},
	} {
		got, ok := byID[c.id]
		if ok != c.serving {
			t.Fatalf("%s：在名单里=%v，期望 %v", c.name, ok, c.serving)
		}
		if ok && got.Admin != c.wantAdmin {
			t.Fatalf("%s：Admin=%v，期望 %v", c.name, got.Admin, c.wantAdmin)
		}
	}

	// 撤销后下一次读就不再带标记，流量用尽的订阅也回到被移出
	admins.set(adminExhaustedUser, false)
	list, err = e.svc.ServingSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := servingByID(list)[subAdminExhausted.ID]; ok {
		t.Fatal("撤销管理员后，流量用尽的订阅应被移出名单")
	}
}

// 没装配管理员名单（nil）时一切照旧：没有 Admin 标记、没有流量豁免。
func TestServingWithoutAdminDirectoryPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	sub := provision(t, e, ctx, newUser(t, e, ctx), planID, versionID, "")
	exhausted := provision(t, e, ctx, newUser(t, e, ctx), planID, versionID, "")
	setConsumed(t, e, ctx, exhausted.ID, MetricTraffic, PeriodCycle, 10*gib)

	list, err := e.svc.ServingSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := servingByID(list)
	if got, ok := byID[sub.ID]; !ok || got.Admin {
		t.Fatalf("未装配时订阅仍可服务且不是管理员: %+v %v", got, ok)
	}
	if _, ok := byID[exhausted.ID]; ok {
		t.Fatal("未装配时流量用尽的订阅仍应被移出")
	}
}

// 拉取侧：管理员拉取时 NodeQuery.Admin 为真，普通用户为假；读管理员名单失败按内部错误处理，不降级成普通用户。
func TestPullPassesAdminToNodeSourcePG(t *testing.T) {
	de, ctx, user, _, token := setupPull(t)
	admins := &fakeAdmins{}
	de.svc.UseAdmins(admins)

	if _, err := pull(de, ctx, token, testPrefix); err != nil {
		t.Fatal(err)
	}
	admins.set(user, true)
	if _, err := pull(de, ctx, token, testPrefix); err != nil {
		t.Fatal(err)
	}
	de.nodes.mu.Lock()
	qs := append([]NodeQuery(nil), de.nodes.queries...)
	de.nodes.mu.Unlock()
	if len(qs) != 2 || qs[0].Admin || !qs[1].Admin {
		t.Fatalf("NodeQuery.Admin 应依次为 false、true: %+v", qs)
	}

	admins.mu.Lock()
	admins.err = context.DeadlineExceeded
	admins.mu.Unlock()
	if _, err := pull(de, ctx, token, testPrefix); err == nil {
		t.Fatal("读管理员名单失败应让拉取失败，不能当成普通用户")
	}
}

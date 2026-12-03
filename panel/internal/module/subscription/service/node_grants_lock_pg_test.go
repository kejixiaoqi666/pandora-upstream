package service

// 授权与订阅的锁序：所有路径先锁订阅、后锁授权行（lockGrantTarget）。下面两个并发用例在 P3.5 复审里实测过反序时的死锁：
// 改绑对履约 40 轮 39 轮 40P01（被牺牲的是履约，整笔结算回滚）；交叉改绑对终止 40 轮 33 轮。

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const lockRaceRounds = 30

// raceAll 同时放开这些函数，等全部返回。
func raceAll(fs ...func() error) []error {
	out := make([]error, len(fs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, f := range fs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out[i] = f()
		}()
	}
	close(start)
	wg.Wait()
	return out
}

func isDeadlock(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "40P01") || strings.Contains(err.Error(), "deadlock"))
}

// 用户（或后台）把授权从 X 改绑到 Z 的同时，这个节点的续买单（下单时选的 Z）付款履约：两边都要成功，不许死锁。
func TestNodeGrantRebindRacesPurchaseWithoutDeadlockPG(t *testing.T) {
	e, _, gn := newGrantEnv(t)
	ctx := context.Background()
	plan, ver := newPlan(t, e, ctx)
	for i := range lockRaceRounds {
		u := newUser(t, e, ctx)
		actx := adminCtx(ctx, newUser(t, e, ctx))
		x := provision(t, e, ctx, u, plan, ver, "x")
		z := provision(t, e, ctx, u, plan, ver, "z")
		n := grantNode(t, e, ctx, gn, fmt.Sprintf("lock-rp-%d", i))
		sellNode(t, e, ctx, n, plan)
		exp := time.Now().Add(72 * time.Hour)
		g, err := e.svc.CreateNodeGrant(actx, NodeGrantInput{NodeID: n, UserID: u, SubscriptionID: &x.ID, ExpiresAt: &exp})
		if err != nil {
			t.Fatal(err)
		}
		in := NodePurchase{UserID: u, NodeID: n, OrderID: newOrder(t, e, ctx, u, "new", nil), OrderNo: fmt.Sprintf("LK-%d", i),
			Interval: "month", IntervalCount: 1, PaidAt: time.Now().UTC().Truncate(time.Second), SubscriptionID: &z.ID}
		rebind := func() error { return e.svc.BindMyNodeGrant(ctx, u, g.ID, z.ID) }
		if i%2 == 1 { // 单数轮走后台改绑
			rebind = func() error {
				_, err := e.svc.UpdateNodeGrant(actx, g.ID, NodeGrantPatch{SubscriptionID: &z.ID})
				return err
			}
		}
		res := raceAll(rebind, func() error { _, _, err := e.svc.ApplyNodePurchase(ctx, in); return err })
		for k, name := range []string{"改绑", "履约"} {
			if res[k] != nil {
				t.Fatalf("第 %d 轮%s失败（死锁=%v）：%v", i, name, isDeadlock(res[k]), res[k])
			}
		}
		var bound uuid.UUID
		var end time.Time
		if err := e.row(ctx, `SELECT subscription_id, expires_at FROM node_grants WHERE id = ?`, g.ID).Scan(&bound, &end); err != nil {
			t.Fatal(err)
		}
		if bound != z.ID || !end.After(exp.Add(24*time.Hour)) {
			t.Fatalf("第 %d 轮：授权应绑在 Z 上并顺延一个月，得到 %s、到期 %s", i, bound, end)
		}
	}
}

// 两条授权交叉改绑（X→Z、Z→X）的同时后台终止 X 与 Z：不许死锁，终止都成功，
// 结束后两份都不在名单里、也没有有效授权还绑在它们上面（不会把授权绑回刚终止的订阅）。
func TestNodeGrantCrossRebindRacesTerminateWithoutDeadlockPG(t *testing.T) {
	e, _, gn := newGrantEnv(t)
	ctx := context.Background()
	plan, ver := newPlan(t, e, ctx)
	for i := range lockRaceRounds {
		u := newUser(t, e, ctx)
		actx := adminCtx(ctx, newUser(t, e, ctx))
		x := provision(t, e, ctx, u, plan, ver, "x")
		z := provision(t, e, ctx, u, plan, ver, "z")
		n1, n2 := grantNode(t, e, ctx, gn, fmt.Sprintf("lock-a-%d", i)), grantNode(t, e, ctx, gn, fmt.Sprintf("lock-b-%d", i))
		sellNode(t, e, ctx, n1, plan)
		sellNode(t, e, ctx, n2, plan)
		g1, err := e.svc.CreateNodeGrant(actx, NodeGrantInput{NodeID: n1, UserID: u, SubscriptionID: &x.ID})
		if err != nil {
			t.Fatal(err)
		}
		g2, err := e.svc.CreateNodeGrant(actx, NodeGrantInput{NodeID: n2, UserID: u, SubscriptionID: &z.ID})
		if err != nil {
			t.Fatal(err)
		}
		res := raceAll(
			func() error { return e.svc.BindMyNodeGrant(ctx, u, g1.ID, z.ID) },
			func() error { return e.svc.BindMyNodeGrant(ctx, u, g2.ID, x.ID) },
			func() error { _, err := e.svc.AdminTerminate(actx, x.ID, "并发终止"); return err },
			func() error { _, err := e.svc.AdminTerminate(actx, z.ID, "并发终止"); return err },
		)
		for k, err := range res {
			switch {
			case err == nil:
			case isDeadlock(err):
				t.Fatalf("第 %d 轮第 %d 方死锁：%v", i, k, err)
			case k >= 2:
				t.Fatalf("第 %d 轮终止失败：%v", i, err)
			case grantCode(err) != errs.ValidationFailed:
				// 改绑晚于终止时目标已停用，只许回「这一份不能放」
				t.Fatalf("第 %d 轮改绑回了意外的错误：%v", i, err)
			}
		}
		list, err := e.svc.ServingSubscriptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []uuid.UUID{x.ID, z.ID} {
			if _, ok := servingByID(list)[id]; ok {
				t.Fatalf("第 %d 轮：已终止的 %s 还在名单里", i, id)
			}
		}
		var n int
		if err := e.row(ctx, `SELECT count(*) FROM node_grants WHERE status = 'active' AND subscription_id IN (?, ?)`, x.ID, z.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("第 %d 轮：还有 %d 条有效授权绑在已终止的订阅上", i, n)
		}
	}
}

// 后台改绑读授权时它已绑在目标 Z 上（不锁 Z），锁住授权行时却被另一个事务改绑到 X：已锁授权行不能回头锁订阅，回 409 让管理员刷新，
// 授权留在 X 上。另一个事务先拿着授权行锁不提交，等后台改绑卡在这把锁上再提交。
func TestAdminRebindConflictsWhenGrantMovedAfterReadPG(t *testing.T) {
	e, _, gn := newGrantEnv(t)
	ctx := context.Background()
	plan, ver := newPlan(t, e, ctx)
	u := newUser(t, e, ctx)
	actx := adminCtx(ctx, newUser(t, e, ctx))
	x := provision(t, e, ctx, u, plan, ver, "x")
	z := provision(t, e, ctx, u, plan, ver, "z")
	n := grantNode(t, e, ctx, gn, "lock-moved")
	sellNode(t, e, ctx, n, plan)
	g, err := e.svc.CreateNodeGrant(actx, NodeGrantInput{NodeID: n, UserID: u, SubscriptionID: &z.ID})
	if err != nil {
		t.Fatal(err)
	}
	moved, release, moverDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		moverDone <- e.svc.tx.Do(ctx, func(ctx context.Context) error {
			if _, _, err := e.svc.lockGrantTarget(ctx, u, x.ID); err != nil {
				return err
			}
			if _, _, err := e.svc.repo.LockNodeGrant(ctx, g.ID); err != nil {
				return err
			}
			if err := e.svc.repo.SetNodeGrantSubscription(ctx, g.ID, x.ID, time.Now()); err != nil {
				return err
			}
			close(moved)
			<-release
			return nil
		})
	}()
	<-moved
	note := "改备注顺带确认放在 Z"
	adminDone := make(chan error, 1)
	go func() {
		_, err := e.svc.UpdateNodeGrant(actx, g.ID, NodeGrantPatch{SubscriptionID: &z.ID, Note: &note})
		adminDone <- err
	}()
	waitForLockWaiter(t, e)
	close(release)
	if err := <-moverDone; err != nil {
		t.Fatal(err)
	}
	if err := <-adminDone; grantCode(err) != errs.Conflict {
		t.Fatalf("锁住时授权已被改走，应回 409，得到 %v", err)
	}
	var bound uuid.UUID
	if err := e.row(ctx, `SELECT subscription_id FROM node_grants WHERE id = ?`, g.ID).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	if bound != x.ID {
		t.Fatalf("授权应留在 X 上，得到 %s", bound)
	}
}

// waitForLockWaiter 等到这个库里有一个会话在等行锁（最多 5 秒）。
func waitForLockWaiter(t *testing.T, e *env) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var n int
		if err := e.row(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
	}
	t.Fatal("5 秒内没有会话在等锁")
}

package service

// 零应付节点单（余额全抵）在建单事务里当场履约：锁序必须与终止、改绑一致（先订阅、后授权行）。
// 原来取价时就对授权加 FOR UPDATE、履约时才锁订阅：P3.5 补审实测对终止 20 轮 20 轮死锁、对改绑 20 轮 19 轮。

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

const zeroPayRaceRounds = 30

func TestZeroPayNodeOrderRacesWithoutDeadlockPG(t *testing.T) {
	// 并发要真提交：newEnv 整个用例在一个事务里
	e, ctx := newCommitEnv(t)
	t.Cleanup(func() { testkit.Truncate(t, testkit.DB(t), "node_products", "nodes", "servers") })
	cat := nodeShopEnv(t, e)
	node := e.mkNode(t, ctx, "并发专线")
	e.mustExec(t, ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node)
	planID, versionID, planPrice := e.mkPlan(t, ctx, 3000, "month")
	prod, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
		PlanID: planID, NodeID: node, Name: "并发专线", AllowNew: true, AllowRenewal: true,
		Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec("10")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	price := prod.Prices[0].ID
	admin := asAdmin(ctx, e.mkUser(t, ctx))

	for _, mode := range []string{"terminate", "rebind"} {
		for i := range zeroPayRaceRounds {
			user := e.mkUser(t, ctx)
			x := e.provision(t, ctx, user, planID, versionID, planPrice, 3000)
			z := e.provision(t, ctx, user, planID, versionID, planPrice, 3000)
			e.giveBalance(t, ctx, user, 1000)
			exp := time.Now().Add(72 * time.Hour)
			g, err := e.subs.CreateNodeGrant(admin, subsvc.NodeGrantInput{NodeID: node, UserID: user, SubscriptionID: &x.ID, ExpiresAt: &exp})
			if err != nil {
				t.Fatal(err)
			}
			// 余额全抵的续费单：terminate 时放进原来绑的 X、同时终止 X；
			// rebind 时授权先没绑、单子放进 Z，同时用户把授权改绑到 Z
			order := NodeOrderInput{PriceID: price, Checkout: Checkout{UseBalance: dec("10")}}
			other := func() error { _, err := e.subs.AdminTerminate(admin, x.ID, "并发终止"); return err }
			if mode == "rebind" {
				e.mustExec(t, ctx, `UPDATE node_grants SET subscription_id = NULL WHERE id = ?`, g.ID)
				order.SubscriptionID = &z.ID
				other = func() error { return e.subs.BindMyNodeGrant(ctx, user, g.ID, z.ID) }
			}
			var created Created
			res := raceZeroPay(
				func() error { c, err := e.svc.CreateNodeOrder(asUser(ctx, user), order); created = c; return err },
				other,
			)
			for k, err := range res {
				if err != nil && (strings.Contains(err.Error(), "40P01") || strings.Contains(err.Error(), "deadlock")) {
					t.Fatalf("%s 第 %d 轮第 %d 方死锁：%v", mode, i, k, err)
				}
			}
			if res[1] != nil {
				t.Fatalf("%s 第 %d 轮另一方应成功：%v", mode, i, res[1])
			}
			// 建单输给另一方时只许回 409（订阅已终止、节点状态刚变了）
			if res[0] != nil && codeOf(res[0]) != errs.Conflict {
				t.Fatalf("%s 第 %d 轮建单回了意外的错误：%v", mode, i, res[0])
			}
			if res[0] == nil && created.Status != StatusFulfilled {
				t.Fatalf("%s 第 %d 轮零应付单应当场履约，状态 %s", mode, i, created.Status)
			}
			switch mode {
			case "terminate":
				if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE subscription_id = ? AND status = 'active'`, x.ID); n != 0 {
					t.Fatalf("第 %d 轮：已终止的订阅上还绑着 %d 条授权", i, n)
				}
			case "rebind":
				if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE id = ? AND subscription_id = ?`, g.ID, z.ID); n != 1 {
					t.Fatalf("第 %d 轮：授权最后应绑在 Z 上", i)
				}
			}
		}
	}
}

// raceZeroPay 同时放开这些函数，等全部返回。
func raceZeroPay(fs ...func() error) []error {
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

// TestZeroPayRenewalRebindLockOrderPG：零应付续费在建单事务里当场履约并改放（原来那份过期且用完，改放到 Z）时，
// 与用户改放到 Z（先锁 Z、后锁授权行）交错不许死锁（C3 补审）。用一个手动事务按用户改放的锁序确定地排出交错：
// 先锁住 Z，等建单停在 Z 的锁上，再去锁授权行。改前建单先锁 X 与授权、履约才锁 Z：建单拿着授权等 Z，
// 手动事务拿着 Z 等授权，库判死锁（40P01）。
func TestZeroPayRenewalRebindLockOrderPG(t *testing.T) {
	e, ctx := newCommitEnv(t)
	t.Cleanup(func() { testkit.Truncate(t, testkit.DB(t), "node_products", "nodes", "servers") })
	sh := newRebindShop(t, e, ctx, "epay-node-lock")
	admin := asAdmin(ctx, e.mkUser(t, ctx))
	user := e.mkUser(t, ctx)
	x := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	z := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	e.giveBalance(t, ctx, user, 1000)
	exp := time.Now().Add(72 * time.Hour)
	g, err := e.subs.CreateNodeGrant(admin, subsvc.NodeGrantInput{NodeID: sh.node, UserID: user, SubscriptionID: &x.ID, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	expireWithTraffic(t, e, ctx, x.ID, false, 1000)

	held, release := make(chan struct{}), make(chan struct{})
	manual := make(chan error, 1)
	go func() {
		manual <- e.txm.Do(ctx, func(ctx context.Context) error {
			err := e.exec(ctx, `SELECT 1 FROM subscriptions WHERE id = ? FOR NO KEY UPDATE`, z.ID)
			close(held)
			if err != nil {
				return err
			}
			<-release
			return e.exec(ctx, `SELECT 1 FROM node_grants WHERE id = ? FOR UPDATE`, g.ID)
		})
	}()
	<-held
	created := make(chan error, 1)
	go func() {
		_, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: sh.price, Checkout: Checkout{UseBalance: dec("10")}})
		created <- err
	}()
	waitLockWaiter(t, e, ctx) // 等建单停在 Z 的锁上
	close(release)
	for _, r := range []struct {
		name string
		err  error
	}{{"手动改放", <-manual}, {"零应付建单", <-created}} {
		if r.err != nil {
			t.Fatalf("%s 失败（死锁即锁序反了）：%v", r.name, r.err)
		}
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE id = ? AND subscription_id = ?`, g.ID, z.ID); n != 1 {
		t.Fatal("续费履约后授权应改放到 Z")
	}
}

// waitLockWaiter 等到库里有一个会话在等行锁（确定地排出交错用），5 秒内没等到就失败。
func waitLockWaiter(t *testing.T, e *env, ctx context.Context) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if e.count(t, ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("5 秒内没有会话停在行锁上")
		}
	}
}

// pauseBeforeApply 包住 subscription 端口：零应付单在建单事务里履约（ApplyNodePurchase）之前停住，等放行，
// 这时建单已经锁住订阅与授权行（LockNodePurchase）。
type pauseBeforeApply struct {
	Subscriptions
	reached, proceed chan struct{}
}

func (p *pauseBeforeApply) ApplyNodePurchase(ctx context.Context, in subsvc.NodePurchase) (*uuid.UUID, error) {
	close(p.reached)
	<-p.proceed
	return p.Subscriptions.ApplyNodePurchase(ctx, in)
}

// TestZeroPayNodeOrderNewSubDuringCreatePG：零应付续费建单锁住订阅与授权之后、同一事务里履约之前，用户新开了一份能放这个节点的
// 订阅 C 并改放过去（先锁 C、再等授权行）：不许死锁（C3 第三轮补审，Opus 实测 40P01）。履约只从建单锁过的那组订阅里挑，
// 不再去锁新读到的 C。改前履约重新枚举候选、去锁 C，而它已持有授权行。
func TestZeroPayNodeOrderNewSubDuringCreatePG(t *testing.T) {
	e, ctx := newCommitEnv(t)
	t.Cleanup(func() { testkit.Truncate(t, testkit.DB(t), "node_products", "nodes", "servers") })
	sh := newRebindShop(t, e, ctx, "epay-node-newsub")
	admin := asAdmin(ctx, e.mkUser(t, ctx))
	user := e.mkUser(t, ctx)
	x := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	e.giveBalance(t, ctx, user, 1000)
	exp := time.Now().Add(72 * time.Hour)
	g, err := e.subs.CreateNodeGrant(admin, subsvc.NodeGrantInput{NodeID: sh.node, UserID: user, SubscriptionID: &x.ID, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	pause := &pauseBeforeApply{Subscriptions: e.svc.subs, reached: make(chan struct{}), proceed: make(chan struct{})}
	e.svc.subs = pause
	t.Cleanup(func() { e.svc.subs = pause.Subscriptions })

	created := make(chan error, 1)
	go func() {
		_, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: sh.price, Checkout: Checkout{UseBalance: dec("10")}})
		created <- err
	}()
	<-pause.reached
	c := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000) // 另一事务开出并提交
	rebind := make(chan error, 1)
	go func() { rebind <- e.subs.BindMyNodeGrant(ctx, user, g.ID, c.ID) }()
	waitLockWaiter(t, e, ctx) // 改放锁住 C、停在授权行上
	close(pause.proceed)
	for _, r := range []struct {
		name string
		err  error
	}{{"零应付建单", <-created}, {"用户改放", <-rebind}} {
		if r.err != nil {
			t.Fatalf("%s 失败（死锁即履约锁了新订阅）：%v", r.name, r.err)
		}
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE id = ? AND subscription_id = ?`, g.ID, c.ID); n != 1 {
		t.Fatal("续费后用户的改放应生效，授权放在 C")
	}
}

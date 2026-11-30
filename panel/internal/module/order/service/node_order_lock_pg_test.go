package service

// 零应付节点单（余额全抵）在建单事务里当场履约：锁序必须与终止、改绑一致（先订阅、后授权行）。
// 原来取价时就对授权加 FOR UPDATE、履约时才锁订阅：P3.5 补审实测对终止 20 轮 20 轮死锁、对改绑 20 轮 19 轮。

import (
	"strings"
	"sync"
	"testing"
	"time"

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

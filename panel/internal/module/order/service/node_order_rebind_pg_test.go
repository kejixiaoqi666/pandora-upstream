package service

import (
	"context"
	"testing"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// rebindShop 搭一个可单买、可续费的节点商品（月付 10 元），返回节点、套餐与版本、价格档与商品。
type rebindShop struct {
	node, plan, version, price, product uuid.UUID
	planPrice                           uuid.UUID
}

func newRebindShop(t *testing.T, e *env, ctx context.Context, provider string) rebindShop {
	t.Helper()
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, provider)
	node := e.mkNode(t, ctx, "香港专线")
	planID, versionID, planPrice := e.mkPlan(t, ctx, 3000, "month")
	if err := e.exec(ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}
	// 商品设成不限流量（0）：这组用例守的是「节点流量记在套餐上」时的改放与提示；带每月流量的（00183）不看套餐流量，
	// 见 TestMeteredNodeRenewalIgnoresPlanTrafficPG
	unmetered := int64(0)
	prod, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
		PlanID: planID, NodeID: node, Name: "香港专线", AllowNew: true, AllowRenewal: true, TrafficBytes: &unmetered,
		Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec("10")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rebindShop{node: node, plan: planID, version: versionID, price: prod.Prices[0].ID, product: prod.ID, planPrice: planPrice}
}

// boundTo 读买家这个节点的有效授权放在哪一份。
func (sh rebindShop) boundTo(t *testing.T, e *env, ctx context.Context, user uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.row(ctx, `SELECT subscription_id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, sh.node, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// notice 读续费报价的提示（各档同一个）。
func (sh rebindShop) notice(t *testing.T, e *env, ctx context.Context, user uuid.UUID) subsvc.RenewalNotice {
	t.Helper()
	q, err := e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteNode, NodeProductID: &sh.product})
	if err != nil || len(q.Quotes) != 1 || q.Quotes[0].PreviousEnd == nil {
		t.Fatalf("续费报价 %+v %v", q, err)
	}
	return q.Quotes[0].RenewalNotice
}

// buy 建一张节点购买单并付款，回调须确认；返回订单 id。
func (sh rebindShop) buy(t *testing.T, e *env, ctx context.Context, user uuid.UUID, chosen *uuid.UUID, provider, ref string) uuid.UUID {
	t.Helper()
	c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: sh.price, SubscriptionID: chosen})
	if err != nil {
		t.Fatal(err)
	}
	if !ackOK(e.payAndNotify(t, ctx, user, c.OrderID, provider, ref)) {
		t.Fatal("回调未确认")
	}
	return c.OrderID
}

// expireWithTraffic 让一份订阅过期 days 天（closed 为真时续费窗口也已关），流量只剩冻住的一期：上限 1000、已用 consumed。
func expireWithTraffic(t *testing.T, e *env, ctx context.Context, sub uuid.UUID, closed bool, consumed int64) {
	t.Helper()
	closedAt := "NULL"
	if closed {
		closedAt = "now() - interval '1 day'"
	}
	if err := e.exec(ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '32 days',
		current_period_end = now() - interval '2 days', renewal_closed_at = `+closedAt+` WHERE id = ?`, sub); err != nil {
		t.Fatal(err)
	}
	setTrafficRow(t, e, ctx, sub, "now() - interval '32 days'", "now() - interval '2 days'", consumed)
}

// setTrafficRow 把一份订阅的流量配额换成一行：上限 1000、已用 consumed，起止是 SQL 表达式。
func setTrafficRow(t *testing.T, e *env, ctx context.Context, sub uuid.UUID, start, end string, consumed int64) {
	t.Helper()
	if err := e.exec(ctx, `DELETE FROM quota_balances WHERE subscription_id = ? AND metric = 'traffic.bytes'`, sub); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `INSERT INTO quota_balances (subscription_id, metric, period, period_start, period_end, limit_value, consumed)
		VALUES (?, 'traffic.bytes', 'cycle', `+start+`, `+end+`, 1000, ?)`, sub, consumed); err != nil {
		t.Fatal(err)
	}
}

// rebindAudits 数一种改放审计：from 原来那份、to 实际放进的。
func rebindAudits(t *testing.T, e *env, ctx context.Context, action string, user, from, to uuid.UUID) int {
	t.Helper()
	var n int
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?
		AND data->>'from_subscription_id' = ? AND data->>'to_subscription_id' = ?`, action, user, from.String(), to.String()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// orderSubscription 读订单上记的那份。
func orderSubscription(t *testing.T, e *env, ctx context.Context, order uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.row(ctx, `SELECT subscription_id FROM orders WHERE id = ?`, order).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// 单买节点续费（待拍板第 90 项，Puck 12-01 定 A）：节点放的那一份已过期、冻住的流量也用完了，续了也用不上：
//   - 名下没有正在用的那份时，报价提示 no_live_plan；
//   - 有正在用的那份时报价不提示，付款履约把授权改放过去（到期最晚的那份），记审计，订单上记的改成那份，节点在那份上照常用。
//
// 改前续费沿用原来绑的那份，授权顺延了却还绑在用尽的那份上，节点进不了名单。
func TestNodeRenewalRebindsFromExhaustedPG(t *testing.T) {
	e, ctx := newEnv(t)
	sh := newRebindShop(t, e, ctx, "epay-node-rb")
	user := e.mkUser(t, ctx)
	old := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	sh.buy(t, e, ctx, user, nil, "epay-node-rb", "ref-rb-1")
	if got := sh.boundTo(t, e, ctx, user); got != old.ID {
		t.Fatalf("首次购买应放在原来那份：%s", got)
	}

	// 原来那份过期两天（过了滚动宽限），冻住的最后一期流量用完
	expireWithTraffic(t, e, ctx, old.ID, false, 1000)
	if n := sh.notice(t, e, ctx, user); n != subsvc.RenewalNoLivePlan {
		t.Fatalf("原来那份到期且用完、名下没有正在用的：报价应提示 no_live_plan，得 %q", n)
	}
	// 只到期、流量还有剩的照常能用，不提示
	if err := e.exec(ctx, `UPDATE quota_balances SET consumed = 10 WHERE subscription_id = ?`, old.ID); err != nil {
		t.Fatal(err)
	}
	if n := sh.notice(t, e, ctx, user); n != subsvc.RenewalUsable {
		t.Fatalf("到期但流量还有剩的不该提示：%q", n)
	}
	if err := e.exec(ctx, `UPDATE quota_balances SET consumed = 1000 WHERE subscription_id = ?`, old.ID); err != nil {
		t.Fatal(err)
	}

	// 又开了一份正在用的：不提示；续费付款后改放过去
	live := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	if n := sh.notice(t, e, ctx, user); n != subsvc.RenewalUsable {
		t.Fatalf("名下有正在用的那份时不该提示：%q", n)
	}
	o := sh.buy(t, e, ctx, user, nil, "epay-node-rb", "ref-rb-2")
	if got := sh.boundTo(t, e, ctx, user); got != live.ID {
		t.Fatalf("续费后应改放到正在用的那份 %s，实际 %s", live.ID, got)
	}
	if n := rebindAudits(t, e, ctx, "node.grant_rebind_renewal", user, old.ID, live.ID); n != 1 {
		t.Fatalf("改放审计 %d 条，应为 1", n)
	}
	if got := orderSubscription(t, e, ctx, o); got != live.ID {
		t.Fatalf("订单上记的应改成实际放进的 %s，得 %s", live.ID, got)
	}
	mine, err := e.subs.MyNodeGrants(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) == 0 || mine[0].SubscriptionID == nil || *mine[0].SubscriptionID != live.ID || mine[0].State != "active" {
		t.Fatalf("我的独立节点 %+v", mine)
	}
}

// 原来那份续费窗口已关（StateEnded）：买了独立节点，订阅关窗不影响它（待拍板第 97 项，Puck 代定 B），关窗本身不算用不上；
// 续费回到第 90 项的判断：冻住的流量还有剩就照原样续在原来那份上，不提示、不改放；用完了才改放到正在用的那份。
// 改前（C3 第二轮）关窗一律当用不上，有流量也改放走。
func TestNodeRenewalWindowClosedPG(t *testing.T) {
	e, ctx := newEnv(t)
	sh := newRebindShop(t, e, ctx, "epay-node-end")
	user := e.mkUser(t, ctx)
	old := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	sh.buy(t, e, ctx, user, nil, "epay-node-end", "ref-end-1")
	live := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	expireWithTraffic(t, e, ctx, old.ID, true, 10) // 窗口已关，冻住的流量还剩很多
	if n := sh.notice(t, e, ctx, user); n != subsvc.RenewalUsable {
		t.Fatalf("窗口已关但流量还有剩：续了照常能用，不该提示，得 %q", n)
	}
	o := sh.buy(t, e, ctx, user, nil, "epay-node-end", "ref-end-2")
	if got := sh.boundTo(t, e, ctx, user); got != old.ID {
		t.Fatalf("窗口已关但流量还有剩：应照原样续在原来那份 %s，实际 %s", old.ID, got)
	}
	if n := rebindAudits(t, e, ctx, "node.grant_rebind_renewal", user, old.ID, live.ID); n != 0 {
		t.Fatalf("不该有改放审计：%d", n)
	}
	if got := orderSubscription(t, e, ctx, o); got != old.ID {
		t.Fatalf("没改放时订单记原来那份：%s", got)
	}

	// 冻住的流量用完：改放到正在用的那份
	if err := e.exec(ctx, `UPDATE quota_balances SET consumed = 1000 WHERE subscription_id = ?`, old.ID); err != nil {
		t.Fatal(err)
	}
	o = sh.buy(t, e, ctx, user, nil, "epay-node-end", "ref-end-3")
	if got := sh.boundTo(t, e, ctx, user); got != live.ID {
		t.Fatalf("窗口已关且用完：续费后应改放到正在用的那份 %s，实际 %s", live.ID, got)
	}
	if n := rebindAudits(t, e, ctx, "node.grant_rebind_renewal", user, old.ID, live.ID); n != 1 {
		t.Fatalf("改放审计 %d 条，应为 1", n)
	}
	if got := orderSubscription(t, e, ctx, o); got != live.ID {
		t.Fatalf("订单上记的应改成实际放进的 %s，得 %s", live.ID, got)
	}
}

// 下单后、付款前用户自己把节点从原来那份改放到另一份：履约照用户的改放续（不覆盖），订单上记的改成授权实际放着的那份
// （C3 第三轮补审）。改前续期按新那份走，订单仍记原来那份。
func TestNodeRenewalAfterManualRebindRecordsActualPG(t *testing.T) {
	e, ctx := newEnv(t)
	sh := newRebindShop(t, e, ctx, "epay-node-man")
	user := e.mkUser(t, ctx)
	a := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	sh.buy(t, e, ctx, user, nil, "epay-node-man", "ref-man-1")
	b := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: sh.price})
	if err != nil {
		t.Fatal(err)
	}
	if got := orderSubscription(t, e, ctx, c.OrderID); got != a.ID {
		t.Fatalf("续费单记原来那份：%s", got)
	}
	var grant uuid.UUID
	if err := e.row(ctx, `SELECT id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, sh.node, user).Scan(&grant); err != nil {
		t.Fatal(err)
	}
	if err := e.subs.BindMyNodeGrant(ctx, user, grant, b.ID); err != nil {
		t.Fatal(err)
	}
	if !ackOK(e.payAndNotify(t, ctx, user, c.OrderID, "epay-node-man", "ref-man-2")) {
		t.Fatal("回调未确认")
	}
	if got := sh.boundTo(t, e, ctx, user); got != b.ID {
		t.Fatalf("用户自己的改放不该被覆盖：应在 %s，实际 %s", b.ID, got)
	}
	if got := orderSubscription(t, e, ctx, c.OrderID); got != b.ID {
		t.Fatalf("订单上记的应是授权实际放着的那份 %s，得 %s", b.ID, got)
	}
}

// 新买：订单选的那份锁后仍能用就放它；付款前它已用不上（过期且冻住的流量用完）才改放到到期最晚的那份正在用的，
// 写审计 node.grant_rebind_purchase（原来选的与实际放进的），订单上记的改成实际放进的（C3 补审）。
// 改前新买也被静默改放：授权在别的那份上，订单仍记原来选的，没有审计。
func TestNodeFirstPurchaseRedirectPG(t *testing.T) {
	e, ctx := newEnv(t)
	sh := newRebindShop(t, e, ctx, "epay-node-new")
	user := e.mkUser(t, ctx)
	chosen := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	other := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: sh.price, SubscriptionID: &chosen.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := orderSubscription(t, e, ctx, c.OrderID); got != chosen.ID {
		t.Fatalf("下单时订单记选的那份：%s", got)
	}
	// 付款前选的那份过期、冻住的流量用完
	expireWithTraffic(t, e, ctx, chosen.ID, false, 1000)
	if !ackOK(e.payAndNotify(t, ctx, user, c.OrderID, "epay-node-new", "ref-new-1")) {
		t.Fatal("回调未确认")
	}
	if got := sh.boundTo(t, e, ctx, user); got != other.ID {
		t.Fatalf("选的那份付款前已用不上，应改放到正在用的那份 %s，实际 %s", other.ID, got)
	}
	if n := rebindAudits(t, e, ctx, "node.grant_rebind_purchase", user, chosen.ID, other.ID); n != 1 {
		t.Fatalf("新买改放审计 %d 条，应为 1", n)
	}
	if got := orderSubscription(t, e, ctx, c.OrderID); got != other.ID {
		t.Fatalf("订单上记的应改成实际放进的 %s，得 %s", other.ID, got)
	}
}

// 待拍板第 91 项（Puck 12-01 定 A）：原来那份还在生效中，但已是到期前最后一期、流量用完（不会再滚动，过期后冻住的也是这一期）：
// 续费不自动改放，报价提示 traffic_used_up（与第 90 项的 no_live_plan 区分）；还会滚到下一期的不提示。
// 改前生效中的一律当能用，不提示。
func TestNodeRenewalLastPeriodUsedUpPG(t *testing.T) {
	e, ctx := newEnv(t)
	sh := newRebindShop(t, e, ctx, "epay-node-last")
	user := e.mkUser(t, ctx)
	old := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	sh.buy(t, e, ctx, user, nil, "epay-node-last", "ref-last-1")
	other := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)

	// 本期到订阅期末、用完：最后一期
	setTrafficRow(t, e, ctx, old.ID, "now() - interval '3 days'", "(SELECT current_period_end FROM subscriptions WHERE id = '"+old.ID.String()+"')", 1000)
	if n := sh.notice(t, e, ctx, user); n != subsvc.RenewalTrafficUsedUp {
		t.Fatalf("最后一期用完：报价应提示 traffic_used_up，得 %q", n)
	}
	// 本期在订阅期末之前结束（还会滚到下一期）：只是暂停，不提示
	setTrafficRow(t, e, ctx, old.ID, "now() - interval '3 days'", "now() + interval '2 days'", 1000)
	if n := sh.notice(t, e, ctx, user); n != subsvc.RenewalUsable {
		t.Fatalf("还会滚到下一期的不该提示：%q", n)
	}
	setTrafficRow(t, e, ctx, old.ID, "now() - interval '3 days'", "(SELECT current_period_end FROM subscriptions WHERE id = '"+old.ID.String()+"')", 1000)
	o := sh.buy(t, e, ctx, user, nil, "epay-node-last", "ref-last-2")
	if got := sh.boundTo(t, e, ctx, user); got != old.ID {
		t.Fatalf("最后一期用完的不自动改放，应仍在原来那份 %s，实际 %s", old.ID, got)
	}
	if n := rebindAudits(t, e, ctx, "node.grant_rebind_renewal", user, old.ID, other.ID); n != 0 {
		t.Fatalf("不该有改放审计：%d", n)
	}
	if got := orderSubscription(t, e, ctx, o); got != old.ID {
		t.Fatalf("没改放时订单记原来那份：%s", got)
	}
}

// 节点单待付时选的那份被后台终止（授权被解绑、名下没有别的能放的）：付款照常履约，授权哪份都不放，订单上记的也写成空，
// 与授权一致（C3 第四轮补审）；新买与续费各一遍。改前 ApplyNodePurchase 返回 nil 时订单不写，仍记着被终止的那份。
func TestNodeOrderTargetTerminatedRecordsNoSubscriptionPG(t *testing.T) {
	for _, renewal := range []bool{false, true} {
		t.Run(map[bool]string{false: "新买", true: "续费"}[renewal], func(t *testing.T) {
			e, ctx := newEnv(t)
			sh := newRebindShop(t, e, ctx, "epay-node-term")
			user := e.mkUser(t, ctx)
			admin := asAdmin(ctx, e.mkUser(t, ctx))
			a := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
			if renewal {
				sh.buy(t, e, ctx, user, nil, "epay-node-term", "ref-term-0")
			}
			c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: sh.price, SubscriptionID: &a.ID})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.subs.AdminTerminate(admin, a.ID, "待付时终止"); err != nil {
				t.Fatal(err)
			}
			if !ackOK(e.payAndNotify(t, ctx, user, c.OrderID, "epay-node-term", "ref-term-1")) {
				t.Fatal("回调未确认")
			}
			var status string
			var orderSub, grantSub *uuid.UUID
			if err := e.row(ctx, `SELECT status, subscription_id FROM orders WHERE id = ?`, c.OrderID).Scan(&status, &orderSub); err != nil {
				t.Fatal(err)
			}
			if err := e.row(ctx, `SELECT subscription_id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, sh.node, user).Scan(&grantSub); err != nil {
				t.Fatal(err)
			}
			if status != "fulfilled" || grantSub != nil || orderSub != nil {
				t.Fatalf("续费=%v：应已履约、授权与订单都不记哪一份，得 status=%s 授权=%v 订单=%v", renewal, status, grantSub, orderSub)
			}
		})
	}
}

// 第 97 项（C3 第四轮补）：原来那份续费窗口已关，关窗时绑着授权、链接没吊销；续费单待付期间授权先到期，再付款：
// 原来那份链接还有效、冻住的流量没用完，照样能用，新授权放回原来那份，节点照常用（不看它此刻还有没有有效授权）。
// 对照：关窗时链接已被吊销的那份（升级前关窗的）用不上，名下又没有正在用的那份，新授权哪份都不放。
// 改前「已结束」要求还绑着有效授权，授权一到期就判用不上，新授权哪份都不放。
func TestNodeRenewalGrantExpiredAfterClosePG(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		t.Run(map[bool]string{false: "链接有效", true: "链接已吊销"}[revoked], func(t *testing.T) {
			e, ctx := newEnv(t)
			sh := newRebindShop(t, e, ctx, "epay-node-gexp")
			user := e.mkUser(t, ctx)
			old := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
			sh.buy(t, e, ctx, user, nil, "epay-node-gexp", "ref-gexp-1")
			// 过期 31 天、冻住的那一期只用了 10（上限 1000），走真实的到期扫描关窗：绑着有效授权，不吊销链接
			if err := e.exec(ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '61 days',
				current_period_end = now() - interval '31 days' WHERE id = ?`, old.ID); err != nil {
				t.Fatal(err)
			}
			setTrafficRow(t, e, ctx, old.ID, "now() - interval '61 days'", "now() - interval '31 days'", 10)
			if _, err := e.subs.ExpireDue(ctx); err != nil {
				t.Fatal(err)
			}
			var closed, creds int
			if err := e.row(ctx, `SELECT count(*) FROM subscriptions WHERE id = ? AND renewal_closed_at IS NOT NULL`, old.ID).Scan(&closed); err != nil || closed != 1 {
				t.Fatalf("到期扫描应已关窗：%d %v", closed, err)
			}
			if revoked {
				if err := e.exec(ctx, `UPDATE subscription_credentials SET status = 'revoked', revoked_at = now(), revoked_reason = 'renewal_closed'
					WHERE subscription_id = ? AND status = 'active'`, old.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.row(ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, old.ID).Scan(&creds); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{false: 1, true: 0}[revoked]; creds != want {
				t.Fatalf("前提：有效凭据应 %d 条，得 %d", want, creds)
			}
			c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: sh.price})
			if err != nil {
				t.Fatal(err)
			}
			// 待付期间授权到期（周期任务还没翻状态）
			if err := e.exec(ctx, `UPDATE node_grants SET expires_at = now() - interval '1 minute' WHERE node_id = ? AND user_id = ? AND status = 'active'`, sh.node, user); err != nil {
				t.Fatal(err)
			}
			if !ackOK(e.payAndNotify(t, ctx, user, c.OrderID, "epay-node-gexp", "ref-gexp-2")) {
				t.Fatal("回调未确认")
			}
			var grantSub *uuid.UUID
			if err := e.row(ctx, `SELECT subscription_id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active' AND expires_at > now()`, sh.node, user).Scan(&grantSub); err != nil {
				t.Fatal(err)
			}
			if !revoked {
				if grantSub == nil || *grantSub != old.ID {
					t.Fatalf("链接还有效、流量没用完：新授权应放回原来那份 %s，得 %v", old.ID, grantSub)
				}
				if got := orderSubscription(t, e, ctx, c.OrderID); got != old.ID {
					t.Fatalf("订单应记原来那份 %s，得 %s", old.ID, got)
				}
				mine, err := e.subs.MyNodeGrants(ctx, user)
				if err != nil || len(mine) == 0 || mine[0].State != "active" {
					t.Fatalf("我的独立节点应在用：%+v %v", mine, err)
				}
			} else if grantSub != nil {
				t.Fatalf("链接已吊销的那份用不上、也没有正在用的：新授权不该放进任何一份，得 %v", grantSub)
			}
		})
	}
}

// TestMeteredNodeRenewalIgnoresPlanTrafficPG：带每月流量的独立节点（00183，用户 2026-12-02 定「给独立节点套餐单独做流量计费」）
// 不用套餐流量：原来那份已过期、冻住的流量用完，续费报价不提示、履约不改放，节点照常用（只看自己的流量）。
// 对照 TestNodeRenewalRebindsFromExhaustedPG（不限流量的商品同样场景要提示、要改放）。
func TestMeteredNodeRenewalIgnoresPlanTrafficPG(t *testing.T) {
	e, ctx := newEnv(t)
	sh := newRebindShop(t, e, ctx, "epay-node-met")
	e.mustExec(t, ctx, `UPDATE node_products SET traffic_bytes = 107374182400 WHERE id = ?`, sh.product)
	user := e.mkUser(t, ctx)
	old := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	sh.buy(t, e, ctx, user, nil, "epay-node-met", "ref-met-1")

	expireWithTraffic(t, e, ctx, old.ID, false, 1000)
	if n := sh.notice(t, e, ctx, user); n != subsvc.RenewalUsable {
		t.Fatalf("带流量的节点不看套餐流量，不该提示：%q", n)
	}
	live := e.provision(t, ctx, user, sh.plan, sh.version, sh.planPrice, 3000)
	sh.buy(t, e, ctx, user, nil, "epay-node-met", "ref-met-2")
	if got := sh.boundTo(t, e, ctx, user); got != old.ID {
		t.Fatalf("带流量的节点续费不改放，应仍在原来那份 %s，实际 %s", old.ID, got)
	}
	if n := rebindAudits(t, e, ctx, "node.grant_rebind_renewal", user, old.ID, live.ID); n != 0 {
		t.Fatalf("不该有改放审计：%d", n)
	}
	mine, err := e.subs.MyNodeGrants(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) == 0 || mine[0].State != "active" || mine[0].Traffic == nil || mine[0].Traffic.Limit != 100<<30 {
		t.Fatalf("我的独立节点应在用、带 100G：%+v", mine)
	}
}

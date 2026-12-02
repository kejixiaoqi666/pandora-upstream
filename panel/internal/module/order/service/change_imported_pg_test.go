package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// mkImportedSub 照迁入订阅的样子造一份：0 元价格快照，最近一条开通事件带 import（迁入工具已删，线上还有这样的订阅；事件表只追加，补一条）。
func mkImportedSub(t *testing.T, e *env, ctx context.Context, user, plan, version uuid.UUID) subsvc.Subscription {
	t.Helper()
	sub, err := e.subs.Provision(ctx, subsvc.Provision{
		UserID: user, PlanID: plan, PlanVersionID: version,
		Price: subsvc.PriceSnapshot{Amount: decimal.Zero, Interval: "month", IntervalCount: 1}, Actor: subsvc.Actor{Kind: subsvc.ActorSystem},
	})
	if err != nil {
		t.Fatalf("迁入订阅: %v", err)
	}
	e.mustExec(t, ctx, `INSERT INTO subscription_events (subscription_id, event_type, to_status, actor_kind, payload) VALUES (?, 'activated', 'active', 'system', '{"import":"xboard"}')`, sub.ID)
	return sub
}

// 迁入的订阅没有订单、旧站的付款不在本账本里：换套餐按原套餐在售价估算剩余价值（11-23 起），但只抵不退——
// 估出的抵扣最多抵到新价，多出的不退进余额。
// 历史：11-11 曾按旧套餐现价估剩余价值并把差价退成现金余额，平台白付了钱（11-16 一笔 398.84）；11-16 改成完全不抵，
// 用户从迁入的 240G 换高级 100G 一分钱不抵（11-23），所以改成估算加封顶。
func TestPlanChangeImportedSubscriptionEstimatedCreditNeverRefunds(t *testing.T) {
	for _, tc := range []struct {
		name      string
		periodLen time.Duration
		oldPrice  int64
		newPrice  int64
		capped    bool // 估出的抵扣超过新价，被封顶在新价
	}{
		{"降级到便宜套餐", 60 * day, 2000, 1000, true},
		{"到期日在十年后", 3650 * day, 2000, 1000, true},
		{"升级到贵套餐", 60 * day, 1000, 2000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			user := e.mkUser(t, ctx)
			planA, versionA, _ := e.mkPlan(t, ctx, tc.oldPrice, "month")
			wall := time.Now().UTC().Truncate(time.Microsecond)
			sub := mkImportedSub(t, e, ctx, user, planA, versionA)
			e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`, wall, wall.Add(tc.periodLen), sub.ID)
			at := wall.Add(15 * day)
			e.svc.now = func() time.Time { return at }
			planB, _, priceB := e.mkPlan(t, ctx, tc.newPrice, "month")

			q, exp := e.changeQuote(t, ctx, user, sub.ID, planB)
			newPrice := decimal.NewFromInt(tc.newPrice).Div(decimal.NewFromInt(100))
			if !q.Credit.IsPositive() {
				t.Fatalf("迁入订阅该按估算抵扣，实际 credit=%s", q.Credit)
			}
			if tc.capped {
				mustEq(t, "报价 credit 封顶在新价", q.Credit, newPrice)
			} else if !q.Credit.LessThan(newPrice) {
				t.Fatalf("升级时抵扣应小于新价 %s，实际 %s", newPrice, q.Credit)
			}
			// 报价与建单同口径：封顶才有延长天数，并且已含在报价的期末里；明细标成估算
			if q.CreditDetail == nil || !q.CreditDetail.Estimated {
				t.Fatalf("迁入订阅的报价明细该标成估算：%+v", q.CreditDetail)
			}
			if (q.ExtendDays > 0) != tc.capped {
				t.Fatalf("报价 ExtendDays=%d，封顶=%v", q.ExtendDays, tc.capped)
			}
			// 算出的抵扣（封顶前）不低于实际抵的；封顶时一定更大，页面据此写真实算式
			if q.CreditDetail.Worth.LessThan(q.Credit) || (tc.capped && !q.CreditDetail.Worth.GreaterThan(q.Credit)) {
				t.Fatalf("明细 Worth=%s，实际抵 %s，封顶=%v", q.CreditDetail.Worth, q.Credit, tc.capped)
			}
			mustEq(t, "报价 refund", q.Refund, dec("0"))
			mustEq(t, "报价 total", q.Total, newPrice.Sub(q.Credit))
			if n := e.count(t, ctx, `SELECT count(*) FROM ledger_transactions WHERE kind = ?`, string(ledgersvc.KindPlanChangeRefund)); n != 0 {
				t.Fatalf("不该有 plan_change_refund，实际 %d 笔", n)
			}
			mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("0"))

			// 下单：封顶的单抵扣超出新价的部分折成延长天数记在订单上，履约时加到新周期期末（不退余额）；没封顶的不延长
			before := time.Now()
			c, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
				SubscriptionID: sub.ID, PlanID: planB, PriceID: priceB, Checkout: Checkout{Expect: exp},
			})
			if err != nil {
				t.Fatalf("换套餐下单: %v", err)
			}
			o := e.order(t, ctx, c.OrderID)
			mustEq(t, "订单 proration_credit", o.ProrationCreditAmount, q.Credit)
			if !tc.capped {
				if o.ExtendDays != 0 {
					t.Fatalf("没封顶不该延长，extend_days=%d", o.ExtendDays)
				}
				return
			}
			if o.ExtendDays <= 0 {
				t.Fatalf("抵扣超出新价该折成延长天数，extend_days=%d", o.ExtendDays)
			}
			if c.Status != StatusFulfilled {
				t.Fatalf("状态 %s，期望应付 0 当场生效", c.Status)
			}
			got, err := e.subs.Get(ctx, sub.ID, nil)
			if err != nil {
				t.Fatal(err)
			}
			// 新周期从现在起一个月，再加 extend_days 天
			if want := before.AddDate(0, 1, o.ExtendDays); got.PeriodEnd.Before(want.Add(-time.Minute)) {
				t.Fatalf("期末 %s，期望不早于 %s（一个月 + %d 天）", got.PeriodEnd, want, o.ExtendDays)
			}
			if n := e.count(t, ctx, `SELECT count(*) FROM ledger_transactions WHERE kind = ?`, string(ledgersvc.KindPlanChangeRefund)); n != 0 {
				t.Fatalf("履约后不该有 plan_change_refund，实际 %d 笔", n)
			}
		})
	}
}

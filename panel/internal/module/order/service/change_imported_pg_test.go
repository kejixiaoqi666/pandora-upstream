package service

import (
	"context"
	mrand "math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/money"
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

// 迁入的订阅没有订单、旧系统的付款不在本账本里：换套餐按原套餐在售价估算剩余价值（11-23 起），但只抵不退——
// 估出的抵扣最多抵到新价，多出的不退进余额。
// 历史：11-11 曾按旧套餐现价估剩余价值并把差价退成现金余额，平台白付了钱（11-16 查出过一笔几百元的）；11-16 改成完全不抵，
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

// 估算换套餐单履约后成了新一期的付费单：下一次换套餐、礼品卡换掉（RemainingValue）只按用户实付折算，
// 估出来的抵扣不进付费基数，不会经第二次换套餐退进余额（P3.3 审查 B1：迁入 A 换 B 再换 C，用户没付钱，余额多出 8.99）。
func TestPlanChangeImportedEstimateNotLaunderedOnNextChange(t *testing.T) {
	for _, tc := range []struct {
		name      string
		midPrice  int64 // 第一次换到的套餐价；50 元时按一期价 20.00 折出的抵扣（约 15.00）没被封顶，差价用余额付
		minRefund string
		maxRefund string // 第二次换到 1 元套餐退进余额的区间：只能退实付折算后减去 1.00 的部分
	}{
		{"封顶：用户一分没付", 1000, "0", "0"},
		{"没封顶：用户补了差价约 35.00", 5000, "33.99", "34.01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			user := e.mkUser(t, ctx)
			planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
			wall := time.Now().UTC().Truncate(time.Microsecond)
			sub := mkImportedSub(t, e, ctx, user, planA, versionA)
			e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`, wall.Add(-15*day), wall.Add(45*day), sub.ID)
			planB, _, priceB := e.mkPlan(t, ctx, tc.midPrice, "month")
			planC, _, priceC := e.mkPlan(t, ctx, 100, "month")
			e.giveBalance(t, ctx, user, 5000)

			q1, exp1 := e.changeQuote(t, ctx, user, sub.ID, planB)
			c1, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
				SubscriptionID: sub.ID, PlanID: planB, PriceID: priceB,
				Checkout: Checkout{Expect: &Expect{AsOf: exp1.AsOf, Total: q1.Total, BalanceApplied: q1.Total, Payable: dec("0")}, UseBalance: dec("50")},
			})
			if err != nil {
				t.Fatal(err)
			}
			o1 := e.order(t, ctx, c1.OrderID)
			if c1.Status != StatusFulfilled || !o1.CreditEstimated {
				t.Fatalf("第一次换：状态 %s，credit_estimated=%v，期望当场生效且标成估算", c1.Status, o1.CreditEstimated)
			}
			paid := o1.SubtotalAmount.Sub(o1.ProrationCreditAmount) // 用户为 B 实付的钱
			// 礼品卡换掉走 RemainingValue：剩余价值不超过实付
			if v, _, err := e.svc.RemainingValue(ctx, sub.ID, time.Now()); err != nil || v.GreaterThan(paid) {
				t.Errorf("剩余价值 %s（err=%v），不该超过实付 %s", v, err, paid)
			}

			_, exp2 := e.changeQuote(t, ctx, user, sub.ID, planC)
			c2, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
				SubscriptionID: sub.ID, PlanID: planC, PriceID: priceC, Checkout: Checkout{Expect: exp2},
			})
			if err != nil {
				t.Fatal(err)
			}
			if o2 := e.order(t, ctx, c2.OrderID); o2.CreditEstimated {
				t.Fatal("第二次换不是估算，credit_estimated 应为 false")
			}
			// 余额 = 50 − 实付 + 第二次退的
			refund := e.balanceOf(t, ctx, user).Sub(dec("50").Sub(paid))
			if refund.LessThan(dec(tc.minRefund)) || refund.GreaterThan(dec(tc.maxRefund)) {
				t.Fatalf("第二次换退进余额 %s（实付 %s），期望在 [%s, %s]", refund, paid, tc.minRefund, tc.maxRefund)
			}
			e.assertNoDrift(t, ctx)
		})
	}
}

// 00182 的回填按订阅事件认存量估算单（P3.3 复审 R1）：只看 extend_days > 0 会漏掉没被封顶的（换到贵套餐）、
// 目标是一次性套餐的（一次性不折天数）、还没履约的（升级后付款才履约）。对照：本站买的订阅换贵套餐、
// 迁入订阅换过一次后再换（周期已按本站订单重起）、迁入后到期前付钱续过一期再换（不重起，但本周期有实付单），
// 抵扣都是实付，不能认成估算；全免券续过一期（实付 0）的照样是估算，要认。
// 截出迁移文件里的那条 UPDATE 来跑：先把标记全清成 false 模拟升级前的存量行。
func TestCreditEstimatedBackfillByEvents(t *testing.T) {
	raw, err := os.ReadFile("../../../../db/migrations/00182_order_credit_estimated.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok1 := strings.Cut(string(raw), "-- 回填开始")
	backfill, _, ok2 := strings.Cut(rest, "-- 回填结束")
	if !ok1 || !ok2 {
		t.Fatal("00182 里找不到回填开始、回填结束两行注释")
	}
	_, backfill, _ = strings.Cut(backfill, "\n") // 去掉开始注释这一行的剩余部分

	e, ctx := newEnv(t)
	wall := time.Now().UTC().Truncate(time.Microsecond)
	days := 30
	planOT, _, priceOT := e.mkOneTimePlan(t, ctx, 1000, 100*gib, &days)
	planHi, _, priceHi := e.mkPlan(t, ctx, 5000, "month")
	planLo, _, priceLo := e.mkPlan(t, ctx, 100, "month")
	planA, versionA, priceA := e.mkPlan(t, ctx, 2000, "month")
	imported := func() (uuid.UUID, uuid.UUID) {
		user := e.mkUser(t, ctx)
		e.giveBalance(t, ctx, user, 10000)
		sub := mkImportedSub(t, e, ctx, user, planA, versionA)
		e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`, wall.Add(-15*day), wall.Add(45*day), sub.ID)
		return user, sub.ID
	}
	change := func(user, subID, planID, priceID uuid.UUID, byBalance bool) uuid.UUID {
		t.Helper()
		q, exp := e.changeQuote(t, ctx, user, subID, planID)
		if !q.Credit.IsPositive() {
			t.Fatalf("换套餐该有抵扣，credit=%s", q.Credit)
		}
		co := Checkout{Expect: exp}
		if byBalance {
			co = Checkout{Expect: &Expect{AsOf: exp.AsOf, Total: q.Total, BalanceApplied: q.Total, Payable: dec("0")}, UseBalance: dec("100")}
		}
		c, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
			SubscriptionID: subID, PlanID: planID, PriceID: priceID, Checkout: co,
		})
		if err != nil {
			t.Fatal(err)
		}
		return c.OrderID
	}

	type marked struct {
		name      string
		id        uuid.UUID
		estimated bool
	}
	var want []marked
	u, s := imported()
	want = append(want, marked{"迁入换一次性（封顶、不折天数）", change(u, s, planOT, priceOT, false), true})
	u, s = imported()
	want = append(want, marked{"迁入换贵套餐（没封顶、余额补差价）", change(u, s, planHi, priceHi, true), true})
	u, s = imported()
	pending := change(u, s, planHi, priceHi, false)
	if o := e.order(t, ctx, pending); o.Status == StatusFulfilled {
		t.Fatal("这一单应待付款")
	}
	want = append(want, marked{"迁入换贵套餐（待付款、还没履约）", pending, true})
	u, s = imported()
	change(u, s, planHi, priceHi, true)
	want = append(want, marked{"迁入换过一次后再换便宜（对照）", change(u, s, planLo, priceLo, false), false})
	u, s = imported()
	pa := priceA
	r, err := e.svc.CreateRenewalOrder(asUser(ctx, u), RenewalOrderInput{SubscriptionID: s, PriceID: &pa, Checkout: Checkout{UseBalance: dec("20.00")}})
	if err != nil || r.Status != StatusFulfilled {
		t.Fatalf("迁入订阅到期前续费：%+v %v", r, err)
	}
	want = append(want, marked{"迁入后到期前续了一期再换（本周期有本站实付 20 的单，对照）", change(u, s, planHi, priceHi, true), false})
	// 全免券续的一期实付为 0：运行时付费基数不为正、照样估算，回填也要认，否则再换便宜套餐会把估算退进余额（复审 A1）
	u, s = imported()
	code := couponCode()
	e.mkCoupon(t, ctx, code, 2000)
	r, err = e.svc.CreateRenewalOrder(asUser(ctx, u), RenewalOrderInput{SubscriptionID: s, PriceID: &pa, Checkout: Checkout{CouponCode: code}})
	if err != nil || r.Status != StatusFulfilled {
		t.Fatalf("全免券续费：%+v %v", r, err)
	}
	if ro := e.order(t, ctx, r.OrderID); !ro.SubtotalAmount.Sub(ro.DiscountAmount).Sub(ro.WaivedAmount).IsZero() {
		t.Fatalf("全免券续费单实付应为 0：%+v", ro)
	}
	want = append(want, marked{"迁入后全免券续了一期再换（实付 0）", change(u, s, planHi, priceHi, true), true})
	u = e.mkUser(t, ctx)
	e.giveBalance(t, ctx, u, 20000)
	bought := e.buyNew(t, ctx, u, planA, priceA, Checkout{UseBalance: dec("20.00")})
	want = append(want, marked{"本站新购换贵套餐（对照）", change(u, *e.order(t, ctx, bought.OrderID).SubscriptionID, planHi, priceHi, true), false})

	// 回填与建单时的判断同口径：先核对运行时写下的标记，再清掉模拟存量行
	for _, w := range want {
		if got := e.order(t, ctx, w.id).CreditEstimated; got != w.estimated {
			t.Errorf("建单时 %s：credit_estimated=%v，期望 %v", w.name, got, w.estimated)
		}
	}
	e.mustExec(t, ctx, `UPDATE orders SET credit_estimated = false WHERE kind = 'upgrade'`)
	e.mustExec(t, ctx, backfill)
	for _, w := range want {
		if got := e.order(t, ctx, w.id).CreditEstimated; got != w.estimated {
			t.Errorf("回填后 %s：credit_estimated=%v，期望 %v", w.name, got, w.estimated)
		}
	}
}

// mkLegacyOrder 插一条迁入的旧系统订单（legacy_orders）：kind、status 取旧系统归一后的值，cents 是总额（分）。
func mkLegacyOrder(t *testing.T, e *env, ctx context.Context, user uuid.UUID, kind, status string, cents int64, paidAt time.Time) {
	t.Helper()
	var paid *time.Time
	if status != "cancelled" {
		paid = &paidAt
	}
	e.mustExec(t, ctx, `INSERT INTO legacy_orders (source, source_order_id, trade_no, user_id, kind, status, period, total_amount, created_at, paid_at)
		VALUES ('xboard', ?, ?, ?, ?, ?, 'monthly', ?, ?, ?)`,
		mrand.Int64N(1<<40)+1, "T"+randHex(16), user, kind, status, money.FromCents(cents), paidAt, paid)
}

// 迁入的超长订阅换套餐按旧系统实付折算（用户 11-30 定，待拍板第 64 项）：到期日在 100 年后，按在售价估会估出几十年的钱
// （一例几百元）；按实付折，抵扣最多折到当初实付。留档里只认这位用户最近一笔已完成的新购、续费或升级：
// 更早的大额单、之后取消的单、流量重置单都不算。换到的新套餐比实付贵得多，抵扣不会被新价封顶，所以封顶挡不住错算。
func TestPlanChangeImportedCreditNeverExceedsLegacyPaid(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
	wall := time.Now().UTC().Truncate(time.Microsecond)
	sub := mkImportedSub(t, e, ctx, user, planA, versionA)
	e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
		wall.Add(-10*day), wall.AddDate(100, 0, 0), sub.ID)
	mkLegacyOrder(t, e, ctx, user, "new", "completed", 50000, wall.AddDate(-2, 0, 0))    // 更早的大额单：不是最近一笔
	mkLegacyOrder(t, e, ctx, user, "upgrade", "completed", 6000, wall.AddDate(-1, 0, 0)) // 最近一笔实付：渠道 60.00 + 余额 40.00
	e.mustExec(t, ctx, `UPDATE legacy_orders SET balance_amount = 40.00 WHERE user_id = ? AND kind = 'upgrade'`, user)
	mkLegacyOrder(t, e, ctx, user, "renewal", "cancelled", 90000, wall.AddDate(0, -6, 0))       // 取消的：没付钱
	mkLegacyOrder(t, e, ctx, user, "reset_traffic", "completed", 80000, wall.AddDate(0, -1, 0)) // 流量重置：不是这一份的时长
	e.svc.now = func() time.Time { return wall }
	planB, _, priceB := e.mkPlan(t, ctx, 100000, "month") // 1000 元，远高于实付

	q, exp := e.changeQuote(t, ctx, user, sub.ID, planB)
	paid := dec("100.00")
	if q.Credit.GreaterThan(paid) || q.Credit.LessThan(dec("99.00")) {
		t.Fatalf("报价抵扣 %s，期望不超过实付 %s、约等于实付（剩余比例约 99.97%%）", q.Credit, paid)
	}
	if d := q.CreditDetail; d == nil || !d.Estimated || !d.LegacyPaid || !d.Paid.Equal(paid) || !d.Worth.Equal(q.Credit) {
		t.Fatalf("明细该标成按旧系统实付：%+v", q.CreditDetail)
	}
	if q.ExtendDays != 0 {
		t.Fatalf("没被新价封顶，不该折天数：extend_days=%d", q.ExtendDays)
	}
	mustEq(t, "报价 total", q.Total, dec("1000.00").Sub(q.Credit))

	c, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
		SubscriptionID: sub.ID, PlanID: planB, PriceID: priceB, Checkout: Checkout{Expect: exp},
	})
	if err != nil {
		t.Fatalf("换套餐下单: %v", err)
	}
	o := e.order(t, ctx, c.OrderID)
	mustEq(t, "订单抵扣同报价", o.ProrationCreditAmount, q.Credit)
	if !o.CreditEstimated {
		t.Fatal("按旧系统实付的抵扣不是本站实付，订单仍要标 credit_estimated，免得下一次换套餐把它退进余额")
	}

	// 全额用旧系统余额付的单（总额 0、余额抵扣 30.00）也算实付，不跳过、不落到一期价
	balUser := e.mkUser(t, ctx)
	sub3 := mkImportedSub(t, e, ctx, balUser, planA, versionA)
	e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
		wall.Add(-10*day), wall.AddDate(100, 0, 0), sub3.ID)
	mkLegacyOrder(t, e, ctx, balUser, "renewal", "completed", 0, wall.AddDate(0, -2, 0))
	e.mustExec(t, ctx, `UPDATE legacy_orders SET balance_amount = 30.00 WHERE user_id = ?`, balUser)
	q3, _ := e.changeQuote(t, ctx, balUser, sub3.ID, planB)
	if d := q3.CreditDetail; d == nil || !d.LegacyPaid || !d.Paid.Equal(dec("30.00")) || q3.Credit.GreaterThan(dec("30.00")) {
		t.Fatalf("全额余额付的旧单该按 30.00 实付折：credit=%s %+v", q3.Credit, q3.CreditDetail)
	}

	// 留档里只有取消的单与流量重置单：算没有实付记录，按原套餐一期在售价折算，明细不标实付
	other := e.mkUser(t, ctx)
	sub2 := mkImportedSub(t, e, ctx, other, planA, versionA)
	e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`, wall.Add(-10*day), wall.Add(50*day), sub2.ID)
	mkLegacyOrder(t, e, ctx, other, "new", "cancelled", 3000, wall.AddDate(0, -1, 0))
	mkLegacyOrder(t, e, ctx, other, "reset_traffic", "completed", 3000, wall.AddDate(0, 0, -5))
	q2, _ := e.changeQuote(t, ctx, other, sub2.ID, planB)
	if d := q2.CreditDetail; d == nil || !d.Estimated || d.LegacyPaid {
		t.Fatalf("没有实付记录该按在售价估：%+v", q2.CreditDetail)
	}
}

// PR #73 补审 B1：留档里最近一笔已完成的单实付为 0（渠道与余额都是 0，如全免券续的一期）是「付了 0」，不是「没有记录」。
// 原来先滤掉 0 元单：只有这一笔时落到一期价（抵 19.99、应付 980.01），更早还有一笔 500 元单时错拿那一笔（抵 499.86、
// 应付 500.14）。两种都该抵 0、应付新价 1000。
func TestPlanChangeImportedLatestLegacyZeroPaid(t *testing.T) {
	for _, tc := range []struct {
		name          string
		olderPositive bool
	}{
		{"只有零元单", false},
		{"更早还有一笔 500 元单", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			wall := time.Now().UTC().Truncate(time.Microsecond)
			e.svc.now = func() time.Time { return wall }
			user := e.mkUser(t, ctx)
			planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
			sub := mkImportedSub(t, e, ctx, user, planA, versionA)
			e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
				wall.Add(-10*day), wall.AddDate(100, 0, 0), sub.ID)
			if tc.olderPositive {
				mkLegacyOrder(t, e, ctx, user, "new", "completed", 50000, wall.AddDate(-2, 0, 0))
			}
			mkLegacyOrder(t, e, ctx, user, "renewal", "completed", 0, wall.AddDate(-1, 0, 0)) // 余额抵扣缺省 0
			planB, _, priceB := e.mkPlan(t, ctx, 100000, "month")

			q, exp := e.changeQuote(t, ctx, user, sub.ID, planB)
			if !q.Credit.IsZero() || !q.Total.Equal(dec("1000.00")) {
				t.Fatalf("最近一笔实付 0：抵扣 %s、应付 %s，期望 0 与 1000.00：%+v", q.Credit, q.Total, q.CreditDetail)
			}
			// 不估算，但标出取自旧系统留档（确认页据此说明为什么没有抵扣）
			if d := q.CreditDetail; d == nil || !d.Paid.IsZero() || d.Estimated || !d.LegacyPaid {
				t.Fatalf("明细该是留档实付 0、不是估算：%+v", d)
			}

			c, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
				SubscriptionID: sub.ID, PlanID: planB, PriceID: priceB, Checkout: Checkout{Expect: exp},
			})
			if err != nil {
				t.Fatalf("换套餐下单: %v", err)
			}
			o := e.order(t, ctx, c.OrderID)
			mustEq(t, "订单抵扣", o.ProrationCreditAmount, decimal.Zero)
			mustEq(t, "订单总额", o.TotalAmount, dec("1000.00"))
			mustEq(t, "订单应付", o.PayableAmount, dec("1000.00"))
			if o.CreditEstimated {
				t.Fatal("实付 0、抵扣 0 的单不是估算抵扣，不该标 credit_estimated")
			}
		})
	}
}

// 待拍板第 92 项（12-01 定）：最近一笔是升级单时，旧系统把之前的单折抵（offset）换进了这一单，顺着折抵追到被折抵的旧单，
// 按「升级单自己的实付 + 被折抵旧单的实付（总额 + 余额）」折算（付过钱又用了折抵的也追，协调线程 12-01 定）；
// 前面没有可认领的折抵单的 0 元升级单（赠送、手工 0 元）按 0。旧单之间没有关联字段，按时间认领：
// 每张升级单收走它之前、上一张升级单之后的折抵单，被折抵的升级单再把自己的值交给下一张。
func TestPlanChangeImportedUpgradeFollowsOffset(t *testing.T) {
	type lo struct {
		kind, status string
		cents        int64 // 总额（分）
		balance      string
		monthsAgo    int
	}
	for _, tc := range []struct {
		name   string
		orders []lo
		want   string
	}{
		{"正价旧单折抵成 0 元升级单", []lo{
			{"new", "offset", 20000, "100.00", 24},
			{"upgrade", "completed", 0, "0", 12},
		}, "300.00"},
		{"链式两层折抵", []lo{
			{"new", "offset", 10000, "0", 36},
			{"upgrade", "offset", 0, "0", 24}, // 靠新购折抵来的，自己又被下一张折抵
			{"renewal", "offset", 5000, "0", 18},
			{"upgrade", "completed", 0, "0", 12},
		}, "150.00"},
		{"前面没有折抵单的 0 元升级单", []lo{
			{"new", "completed", 30000, "0", 24},
			{"upgrade", "completed", 0, "0", 12},
		}, "0"},
		{"两张升级单各认各的", []lo{
			{"new", "offset", 30000, "0", 36},
			{"upgrade", "completed", 0, "0", 24}, // 认领了 300 的新购，没被折抵，不传给下一张
			{"renewal", "offset", 8000, "0", 18},
			{"upgrade", "completed", 0, "0", 12},
		}, "80.00"},
		{"自己付了 10 又折抵了一笔 100 的升级单", []lo{
			{"new", "offset", 10000, "0", 24},
			{"upgrade", "completed", 1000, "0", 12},
		}, "110.00"},
		{"链式里中间那张升级单付过钱", []lo{
			{"new", "offset", 10000, "0", 36},
			{"upgrade", "offset", 2000, "0", 24}, // 自己付 20、折抵了 100 的新购，又被下一张折抵：交出 120
			{"renewal", "offset", 5000, "0", 18},
			{"upgrade", "completed", 0, "0", 12},
		}, "170.00"},
		{"同一时刻的折抵单也归这张升级单", []lo{
			{"new", "offset", 4000, "0", 12},
			{"upgrade", "completed", 0, "0", 12},
		}, "40.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			wall := time.Now().UTC().Truncate(time.Microsecond)
			e.svc.now = func() time.Time { return wall }
			user := e.mkUser(t, ctx)
			planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
			sub := mkImportedSub(t, e, ctx, user, planA, versionA)
			e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
				wall.Add(-10*day), wall.AddDate(100, 0, 0), sub.ID)
			for _, o := range tc.orders {
				at := wall.AddDate(0, -o.monthsAgo, 0)
				mkLegacyOrder(t, e, ctx, user, o.kind, o.status, o.cents, at)
				e.mustExec(t, ctx, `UPDATE legacy_orders SET balance_amount = ? WHERE user_id = ? AND created_at = ?`, o.balance, user, at)
			}
			planB, _, priceB := e.mkPlan(t, ctx, 100000, "month") // 1000 元，远高于实付，封顶挡不住

			q, exp := e.changeQuote(t, ctx, user, sub.ID, planB)
			want := dec(tc.want)
			if want.IsZero() {
				if d := q.CreditDetail; !q.Credit.IsZero() || !q.Total.Equal(dec("1000.00")) || d == nil || d.Estimated || !d.LegacyPaid {
					t.Fatalf("抵扣 %s、应付 %s，期望 0 与 1000.00、不是估算：%+v", q.Credit, q.Total, q.CreditDetail)
				}
			} else {
				d := q.CreditDetail
				if d == nil || !d.LegacyPaid || !d.Paid.Equal(want) {
					t.Fatalf("该按被折抵旧单的实付 %s 折：credit=%s %+v", want, q.Credit, d)
				}
				// 剩余比例约 99.97%：抵扣不超过实付，也不明显少于它
				if q.Credit.GreaterThan(want) || q.Credit.LessThan(want.Mul(dec("0.999"))) {
					t.Fatalf("抵扣 %s，期望约等于且不超过 %s", q.Credit, want)
				}
			}
			c, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
				SubscriptionID: sub.ID, PlanID: planB, PriceID: priceB, Checkout: Checkout{Expect: exp},
			})
			if err != nil {
				t.Fatalf("换套餐下单: %v", err)
			}
			o := e.order(t, ctx, c.OrderID)
			mustEq(t, "订单抵扣同报价", o.ProrationCreditAmount, q.Credit)
			if o.CreditEstimated != want.IsPositive() {
				t.Fatalf("credit_estimated=%v：按旧单实付折的要标，实付 0 的不标", o.CreditEstimated)
			}
		})
	}
}

// PR #73 Opus 审查应改 1 的实测那一例（按待拍板第 92 项改）：一张已折抵的新购单 100 元，最近一笔是已完成、总额与余额都为 0 的
// 升级单（旧系统用剩余价值全额换的套餐）；原套餐月价 20、还剩 20/30 天，换到 1000 元。dev 上落到一期价抵 13.33，
// 32301422 上当成实付 0 抵 0；应以被折抵那笔的 100 元为实付：100 × 20/30 = 66.66（向下截到分）。
func TestPlanChangeImportedOffsetFundedUpgradeTwentyOfThirty(t *testing.T) {
	e, ctx := newEnv(t)
	wall := time.Now().UTC().Truncate(time.Microsecond)
	e.svc.now = func() time.Time { return wall }
	user := e.mkUser(t, ctx)
	planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
	sub := mkImportedSub(t, e, ctx, user, planA, versionA)
	e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
		wall.Add(-10*day), wall.Add(20*day), sub.ID)
	mkLegacyOrder(t, e, ctx, user, "new", "offset", 10000, wall.AddDate(0, -3, 0))
	mkLegacyOrder(t, e, ctx, user, "upgrade", "completed", 0, wall.Add(-10*day))
	planB, _, priceB := e.mkPlan(t, ctx, 100000, "month")

	q, exp := e.changeQuote(t, ctx, user, sub.ID, planB)
	if d := q.CreditDetail; d == nil || !d.Estimated || !d.LegacyPaid || !d.Paid.Equal(dec("100.00")) {
		t.Fatalf("该以被折抵的 100.00 为实付：credit=%s %+v", q.Credit, d)
	}
	mustEq(t, "报价抵扣", q.Credit, dec("66.66"))
	mustEq(t, "报价应付", q.Total, dec("933.34"))
	c, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
		SubscriptionID: sub.ID, PlanID: planB, PriceID: priceB, Checkout: Checkout{Expect: exp},
	})
	if err != nil {
		t.Fatalf("换套餐下单: %v", err)
	}
	o := e.order(t, ctx, c.OrderID)
	mustEq(t, "订单抵扣", o.ProrationCreditAmount, dec("66.66"))
	if !o.CreditEstimated {
		t.Fatal("按旧单实付折的抵扣要标 credit_estimated")
	}
}

// 换套餐取「最近一笔」的口径（Opus 审查建议 2）：按 paid_at，同一时刻取旧系统订单号大的那笔；已折抵（offset）的单哪怕更晚
// 也不当最近一笔（它的钱已经算进了折抵它的那张升级单）。
func TestPlanChangeImportedLatestLegacyPick(t *testing.T) {
	e, ctx := newEnv(t)
	wall := time.Now().UTC().Truncate(time.Microsecond)
	e.svc.now = func() time.Time { return wall }
	user := e.mkUser(t, ctx)
	planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
	sub := mkImportedSub(t, e, ctx, user, planA, versionA)
	e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
		wall.Add(-10*day), wall.AddDate(100, 0, 0), sub.ID)
	at := wall.AddDate(0, -2, 0)
	base := mrand.Int64N(1<<40) + 1
	ins := func(id int64, kind, status, total string, paidAt time.Time) {
		e.mustExec(t, ctx, `INSERT INTO legacy_orders (source, source_order_id, trade_no, user_id, kind, status, period, total_amount, created_at, paid_at)
			VALUES ('xboard', ?, ?, ?, ?, ?, 'monthly', ?, ?, ?)`, id, "T"+randHex(16), user, kind, status, total, paidAt, paidAt)
	}
	ins(base+1, "renewal", "completed", "50.00", at) // 同一时刻订单号大的：这一笔
	ins(base, "renewal", "completed", "30.00", at)
	ins(base+2, "new", "offset", "900.00", wall.AddDate(0, -1, 0)) // 更晚但已折抵
	planB, _, _ := e.mkPlan(t, ctx, 100000, "month")

	q, _ := e.changeQuote(t, ctx, user, sub.ID, planB)
	if d := q.CreditDetail; d == nil || !d.LegacyPaid || !d.Paid.Equal(dec("50.00")) {
		t.Fatalf("最近一笔该是同一时刻订单号大的 50.00：credit=%s %+v", q.Credit, d)
	}
}

// 没有旧系统实付记录的迁入订阅（用户 11-30 定）：把原套餐一期在售价当作实付，同一个比例折算，抵扣不超过这一期价。
// 到期日在 100 年后：旧的「本期总时长 × 日价」会估出上万元，新价也远高于一期价，封顶挡不住错算。
// 有同档的取同档（季付 50.00，不取更便宜的月付 20.00），没有同档的取单价最低的一档。
func TestPlanChangeImportedNoRecordCreditNeverExceedsOnePeriod(t *testing.T) {
	e, ctx := newEnv(t)
	wall := time.Now().UTC().Truncate(time.Microsecond)
	e.svc.now = func() time.Time { return wall }
	planB, _, _ := e.mkPlan(t, ctx, 100000, "month") // 1000 元，远高于一期价
	for _, tc := range []struct {
		name string
		snap int // 价格快照的月数
		want string
	}{
		{"同档：季付", 3, "50.00"},
		{"没有同档：取单价最低", 6, "20.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := e.mkUser(t, ctx)
			planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
			e.mustExec(t, ctx, `INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count) VALUES (?, 'subscription', 50.00, 'month', 3)`, planA)
			sub := mkImportedSub(t, e, ctx, user, planA, versionA)
			e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ?, snapshot_interval_count = ? WHERE id = ?`,
				wall.Add(-10*day), wall.AddDate(100, 0, 0), tc.snap, sub.ID)
			q, _ := e.changeQuote(t, ctx, user, sub.ID, planB)
			one := dec(tc.want)
			if !q.Credit.IsPositive() || q.Credit.GreaterThan(one) || q.Credit.LessThan(one.Mul(dec("0.99"))) {
				t.Fatalf("抵扣 %s，期望不超过一期价 %s、约等于它（剩余比例约 99.97%%）：%+v", q.Credit, one, q.CreditDetail)
			}
			if d := q.CreditDetail; d == nil || !d.Estimated || d.LegacyPaid || !d.Paid.Equal(one) || !d.Worth.Equal(q.Credit) {
				t.Fatalf("明细该是按一期价估：%+v", q.CreditDetail)
			}
			if q.ExtendDays != 0 {
				t.Fatalf("没被新价封顶，不该折天数：extend_days=%d", q.ExtendDays)
			}
		})
	}
}

// PR #73 审查 B2 那一例：迁入订阅本期 100 年、原套餐只有月付 20.00、留档里没有实付。旧估法估出上万元的剩余价值，
// 新价 1000 时整单全抵、应付 0，新价 20 时全抵还加一整档 30 天。按一期价当实付：worth 不超过 20，
// 天数只从封顶后的 worth 超出新价的部分折，两种新价都不送天数。
func TestPlanChangeImportedNoRecordHundredYearsMonthly20(t *testing.T) {
	for _, tc := range []struct {
		name     string
		newCents int64
	}{
		{"新价 1000", 100000},
		{"新价 20", 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			wall := time.Now().UTC().Truncate(time.Microsecond)
			e.svc.now = func() time.Time { return wall }
			user := e.mkUser(t, ctx)
			planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
			sub := mkImportedSub(t, e, ctx, user, planA, versionA)
			e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
				wall.Add(-10*day), wall.AddDate(100, 0, 0), sub.ID)
			planB, _, priceB := e.mkPlan(t, ctx, tc.newCents, "month")
			newPrice := money.FromCents(tc.newCents)

			q, exp := e.changeQuote(t, ctx, user, sub.ID, planB)
			one := dec("20.00")
			d := q.CreditDetail
			if d == nil || !d.Estimated || d.LegacyPaid || !d.Paid.Equal(one) {
				t.Fatalf("明细该是按一期价 20.00 估：%+v", d)
			}
			if d.Worth.GreaterThan(one) || q.Credit.GreaterThan(one) {
				t.Fatalf("worth %s、抵扣 %s，都不该超过一期价 %s", d.Worth, q.Credit, one)
			}
			if q.ExtendDays != 0 {
				t.Fatalf("worth 没超过新价 %s，不该折天数：extend_days=%d", newPrice, q.ExtendDays)
			}
			if floor := newPrice.Sub(one); q.Total.LessThan(floor) {
				t.Fatalf("应付 %s，至少该是新价减一期价 %s", q.Total, floor)
			}

			c, err := e.svc.CreatePlanChangeOrder(asUser(ctx, user), PlanChangeOrderInput{
				SubscriptionID: sub.ID, PlanID: planB, PriceID: priceB, Checkout: Checkout{Expect: exp},
			})
			if err != nil {
				t.Fatalf("换套餐下单: %v", err)
			}
			o := e.order(t, ctx, c.OrderID)
			mustEq(t, "订单抵扣同报价", o.ProrationCreditAmount, q.Credit)
		})
	}
}

// PR #73 补审 S4：旧系统留档按用户记、不分订阅。同一用户名下两份迁入订阅时，若都按同一笔 100.00 的旧单折，两份各抵约 97，
// 第一份换完后第二份还能再抵一次，合计到实付的两倍。这种用户谁也不用实付，每份都按原套餐一期价（月付 20.00）兜底并封顶。
func TestPlanChangeImportedTwoSubsShareNoLegacyPaid(t *testing.T) {
	e, ctx := newEnv(t)
	wall := time.Now().UTC().Truncate(time.Microsecond)
	e.svc.now = func() time.Time { return wall }
	user := e.mkUser(t, ctx)
	planA, versionA, _ := e.mkPlan(t, ctx, 2000, "month")
	planB, _, _ := e.mkPlan(t, ctx, 100000, "month") // 1000 元，远高于实付，封顶挡不住
	mkLegacyOrder(t, e, ctx, user, "new", "completed", 10000, wall.AddDate(-1, 0, 0))
	var subs []subsvc.Subscription
	for range 2 {
		sub := mkImportedSub(t, e, ctx, user, planA, versionA)
		e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
			wall.Add(-10*day), wall.AddDate(100, 0, 0), sub.ID)
		subs = append(subs, sub)
	}
	one := dec("20.00")
	total := decimal.Zero
	for i, sub := range subs {
		q, _ := e.changeQuote(t, ctx, user, sub.ID, planB)
		d := q.CreditDetail
		if d == nil || !d.Estimated || d.LegacyPaid || !d.Paid.Equal(one) || q.Credit.GreaterThan(one) {
			t.Fatalf("第 %d 份：两份迁入不该用那笔实付，该按一期价 20.00 封顶：credit=%s %+v", i+1, q.Credit, d)
		}
		total = total.Add(q.Credit)
	}
	if total.GreaterThan(one.Mul(decimal.NewFromInt(2))) {
		t.Fatalf("两份合计抵 %s，不该超过两个一期价", total)
	}

	// 只剩一份迁入的（另一份关了续费窗口、不能再换）照常按实付
	e.mustExec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = ?, current_period_end = ?, renewal_closed_at = ? WHERE id = ?`,
		wall.Add(-70*day), wall.Add(-40*day), wall.Add(-day), subs[1].ID)
	q, _ := e.changeQuote(t, ctx, user, subs[0].ID, planB)
	if d := q.CreditDetail; d == nil || !d.LegacyPaid || !d.Paid.Equal(dec("100.00")) {
		t.Fatalf("另一份已关窗，剩下这份该按实付 100.00 折：credit=%s %+v", q.Credit, q.CreditDetail)
	}
}

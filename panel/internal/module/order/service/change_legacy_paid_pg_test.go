package service

// 迁入订阅换套餐时「旧系统这一期实付」怎么取（change_estimate.go 的 legacyPaidByUser、offsetClaimed、legacyPaid.value）：
// 最近一笔的口径、0 元与没有记录、升级单顺着折抵（offset）追到的旧单，以及原套餐一期价的上限（待拍板第 92、95 项）。

import (
	"context"
	mrand "math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/order/model"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// legacyRow 是一笔迁入的旧单：id 是相对编号（加上每个用例的随机基数），同一秒里的先后靠它；ago 是距现在多久，
// created_at 与 paid_at 都取它、截到秒（Xboard 存 Unix 秒）。
type legacyRow struct {
	id                   int64
	kind, status, amount string // amount 是总额（元）
	balance              string // 旧系统余额抵扣（元），空为 0
	ago                  time.Duration
}

// legacyChange 是一份迁入订阅（原套餐月价 oldCents、本期从 start 前到 end 后）加上留档旧单，换到月价 newCents 的套餐。
type legacyChange struct {
	e      *env
	ctx    context.Context
	user   uuid.UUID
	sub    subsvc.Subscription
	planA  uuid.UUID
	planB  uuid.UUID
	priceB uuid.UUID
}

// upgradeTerms 把这个用户留档里已完成的升级单改成 period 那一档、优惠 discount 元（夹具默认 monthly、优惠 0）。
func (c legacyChange) upgradeTerms(t *testing.T, period, discount string) {
	t.Helper()
	c.e.mustExec(t, c.ctx, `UPDATE legacy_orders SET period = ?, discount_amount = ? WHERE user_id = ? AND kind = 'upgrade' AND status = 'completed'`,
		period, discount, c.user)
}

// oldTier 给原套餐加一档在售价（月价那档由 newLegacyChange 建）；archived 时随即下架。
func (c legacyChange) oldTier(t *testing.T, cents int64, interval string, count int, archived bool) {
	t.Helper()
	c.e.mustExec(t, c.ctx, `INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count) VALUES (?, 'subscription', ?, ?, ?)`,
		c.planA, money.FromCents(cents), interval, count)
	if archived {
		c.archiveOldTier(t, interval, count)
	}
}

// archivedTierAt 给原套餐插一条 ago 之前建的、已下架的价（同一事务里 now() 相同，先后靠显式 created_at）。
func (c legacyChange) archivedTierAt(t *testing.T, cents int64, interval string, count int, ago time.Duration) {
	t.Helper()
	c.e.mustExec(t, c.ctx, `INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count, status, created_at)
		VALUES (?, 'subscription', ?, ?, ?, 'archived', now() - ? * interval '1 second')`,
		c.planA, money.FromCents(cents), interval, count, int64(ago/time.Second))
}

// archiveOldTier 下架原套餐 (interval, count) 那一档在售价。
func (c legacyChange) archiveOldTier(t *testing.T, interval string, count int) {
	t.Helper()
	c.e.mustExec(t, c.ctx, `UPDATE prices SET status = 'archived', row_version = row_version + 1
		WHERE plan_id = ? AND billing_interval = ? AND interval_count = ? AND status = 'active'`, c.planA, interval, count)
}

func newLegacyChange(t *testing.T, oldCents int64, start, end time.Duration, rows []legacyRow, newCents int64) legacyChange {
	t.Helper()
	e, ctx := newEnv(t)
	wall := time.Now().UTC().Truncate(time.Microsecond)
	e.svc.now = func() time.Time { return wall }
	user := e.mkUser(t, ctx)
	planA, versionA, _ := e.mkPlan(t, ctx, oldCents, "month")
	sub := mkImportedSub(t, e, ctx, user, planA, versionA)
	e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = ?, current_period_end = ? WHERE id = ?`,
		wall.Add(-start), wall.Add(end), sub.ID)
	base := mrand.Int64N(1<<40) + 1_000
	for _, r := range rows {
		at := wall.Add(-r.ago).Truncate(time.Second)
		balance := r.balance
		if balance == "" {
			balance = "0"
		}
		e.mustExec(t, ctx, `INSERT INTO legacy_orders (source, source_order_id, trade_no, user_id, kind, status, period, total_amount, balance_amount, created_at, paid_at)
			VALUES ('xboard', ?, ?, ?, ?, ?, 'monthly', ?, ?, ?, ?)`,
			base+r.id, "T"+randHex(16), user, r.kind, r.status, r.amount, balance, at, at)
	}
	planB, _, priceB := e.mkPlan(t, ctx, newCents, "month")
	return legacyChange{e: e, ctx: ctx, user: user, sub: sub, planA: planA, planB: planB, priceB: priceB}
}

func (c legacyChange) quote(t *testing.T) (Quote, *Expect) {
	t.Helper()
	return c.e.changeQuote(t, c.ctx, c.user, c.sub.ID, c.planB)
}

// place 按报价建换套餐单，返回落库的订单。
func (c legacyChange) place(t *testing.T, exp *Expect) model.Order {
	t.Helper()
	res, err := c.e.svc.CreatePlanChangeOrder(asUser(c.ctx, c.user), PlanChangeOrderInput{
		SubscriptionID: c.sub.ID, PlanID: c.planB, PriceID: c.priceB, Checkout: Checkout{Expect: exp},
	})
	if err != nil {
		t.Fatalf("换套餐下单: %v", err)
	}
	return c.e.order(t, c.ctx, res.OrderID)
}

const hundredYears = 100 * 365 * day

// PR #73 补审 B1：留档里最近一笔已完成的单实付为 0（渠道与余额都是 0，如全免券续的一期）是「付了 0」，不是「没有记录」。
// 原来先滤掉 0 元单：只有这一笔时落到一期价（抵 19.99、应付 980.01），更早还有一笔 500 元单时错拿那一笔（抵 499.86、
// 应付 500.14）。两种都该抵 0、应付新价 1000，不估、不标 credit_estimated，明细标出取自留档（确认页据此说明）。
func TestPlanChangeImportedLatestLegacyZeroPaid(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []legacyRow
	}{
		{"只有零元单", []legacyRow{{1, "renewal", "completed", "0", "", 365 * day}}},
		{"更早还有一笔 500 元单", []legacyRow{
			{1, "new", "completed", "500.00", "", 730 * day},
			{2, "renewal", "completed", "0", "", 365 * day},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLegacyChange(t, 2000, 10*day, hundredYears, tc.rows, 100000)
			q, exp := c.quote(t)
			if !q.Credit.IsZero() || !q.Total.Equal(dec("1000.00")) {
				t.Fatalf("最近一笔实付 0：抵扣 %s、应付 %s，期望 0 与 1000.00：%+v", q.Credit, q.Total, q.CreditDetail)
			}
			if d := q.CreditDetail; d == nil || !d.Paid.IsZero() || d.Estimated || !d.LegacyPaid || d.LegacyChain {
				t.Fatalf("明细该是留档实付 0、不是估算、不是追出来的：%+v", d)
			}
			o := c.place(t, exp)
			mustEq(t, "订单抵扣", o.ProrationCreditAmount, decimal.Zero)
			mustEq(t, "订单总额", o.TotalAmount, dec("1000.00"))
			mustEq(t, "订单应付", o.PayableAmount, dec("1000.00"))
			if o.CreditEstimated {
				t.Fatal("实付 0、抵扣 0 的单不是估算抵扣，不该标 credit_estimated")
			}
		})
	}
}

// 待拍板第 92、95 项：最近一笔是升级单时，旧系统把之前已完成的单折抵（offset）进了这一单。这一期的实付 =
// max(升级单自己的实付, min(自己的实付 + 顺着折抵追到的旧单实付, 原套餐一期在售价))：旧系统只把折抵单的剩余价值抵进新单、
// 多出的退回旧余额，追到的全额里有用掉的和退走的钱，所以以一期价为上限；自己付的钱不因上限少算。
// 按时间认领：每张升级单收走它之前、上一张升级单之后的折抵单，被折抵的升级单再把自己的值（不设上限）交给下一张。
// 原套餐月价默认 500，大过追到的合计，认领链算得对不对不被上限盖住；上限另有两例（月价 20）。
func TestPlanChangeImportedUpgradeFollowsOffset(t *testing.T) {
	for _, tc := range []struct {
		name     string
		oldCents int64
		rows     []legacyRow
		want     string
		chain    bool // 实付里含追到的折抵单
	}{
		{"正价旧单折抵成 0 元升级单", 50000, []legacyRow{
			{1, "new", "offset", "200.00", "100.00", 730 * day},
			{2, "upgrade", "completed", "0", "", 365 * day},
		}, "300.00", true},
		{"链式两层折抵", 50000, []legacyRow{
			{1, "new", "offset", "100.00", "", 1095 * day},
			{2, "upgrade", "offset", "0", "", 730 * day}, // 靠新购折抵来的，自己又被下一张折抵
			{3, "renewal", "offset", "50.00", "", 540 * day},
			{4, "upgrade", "completed", "0", "", 365 * day},
		}, "150.00", true},
		{"前面没有折抵单的 0 元升级单", 50000, []legacyRow{
			{1, "new", "completed", "300.00", "", 730 * day},
			{2, "upgrade", "completed", "0", "", 365 * day},
		}, "0", false},
		{"两张升级单各认各的", 50000, []legacyRow{
			{1, "new", "offset", "300.00", "", 1095 * day},
			{2, "upgrade", "completed", "0", "", 730 * day}, // 认领了 300 的新购，没被折抵，不传给下一张
			{3, "renewal", "offset", "80.00", "", 540 * day},
			{4, "upgrade", "completed", "0", "", 365 * day},
		}, "80.00", true},
		{"自己付了 10 又折抵了一笔 100", 50000, []legacyRow{
			{1, "new", "offset", "100.00", "", 730 * day},
			{2, "upgrade", "completed", "10.00", "", 365 * day},
		}, "110.00", true},
		{"链式里中间那张升级单付过钱", 50000, []legacyRow{
			{1, "new", "offset", "100.00", "", 1095 * day},
			{2, "upgrade", "offset", "20.00", "", 730 * day}, // 自己付 20、折抵了 100 的新购，又被下一张折抵：交出 120
			{3, "renewal", "offset", "50.00", "", 540 * day},
			{4, "upgrade", "completed", "0", "", 365 * day},
		}, "170.00", true},
		{"同一时刻的折抵单也归这张升级单", 50000, []legacyRow{
			{1, "new", "offset", "40.00", "", 365 * day},
			{2, "upgrade", "completed", "0", "", 365 * day},
		}, "40.00", true},
		{"追到的合计超过一期价：按一期价", 2000, []legacyRow{
			{1, "new", "offset", "300.00", "", 730 * day},
			{2, "upgrade", "completed", "0", "", 365 * day},
		}, "20.00", true},
		{"自己付的比一期价多：按自己付的", 2000, []legacyRow{
			{1, "new", "offset", "100.00", "", 730 * day},
			{2, "upgrade", "completed", "50.00", "", 365 * day},
		}, "50.00", false}, // max 取到自己付的，没用上追到的
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLegacyChange(t, tc.oldCents, 10*day, hundredYears, tc.rows, 100000) // 新价 1000，远高于实付，封顶挡不住
			q, exp := c.quote(t)
			want := dec(tc.want)
			d := q.CreditDetail
			if d == nil || !d.LegacyPaid || !d.Paid.Equal(want) || d.Estimated != want.IsPositive() || d.LegacyChain != tc.chain {
				t.Fatalf("实付该是 %s（追出来的 %v）：credit=%s %+v", want, tc.chain, q.Credit, d)
			}
			// 剩余比例约 99.97%：抵扣不超过实付，也不明显少于它
			if q.Credit.GreaterThan(want) || q.Credit.LessThan(want.Mul(dec("0.999"))) {
				t.Fatalf("抵扣 %s，期望约等于且不超过 %s", q.Credit, want)
			}
			o := c.place(t, exp)
			mustEq(t, "订单抵扣同报价", o.ProrationCreditAmount, q.Credit)
			mustEq(t, "订单总额", o.TotalAmount, dec("1000.00").Sub(q.Credit))
			if o.CreditEstimated != want.IsPositive() {
				t.Fatalf("credit_estimated=%v：按旧单实付折的要标，实付 0 的不标", o.CreditEstimated)
			}
		})
	}
}

// PR #89 补审阻塞 1（Opus 对照 Xboard OrderService::getSurplusValue / open 实测）：旧系统换套餐时把用户全部已完成的单记成
// 已折抵，只把「合计 × 剩余比例」抵进新单，多出的退回旧余额。把追到的全额当实付会多抵；以原套餐一期价为上限。
// 本期从 1 天前到 29 天后（剩 29/30），期望值按规则手算：
//   - A 降档：年付 100 用了一个月降到月价 5（0 元升级单），换 1000：实付 min(0 + 100, 5) = 5，抵 5 × 29/30 = 4.83，应付 995.17
//     （4e4d4249 抵 96.66）。
//   - B 三年续费后升级：36 张月续费 20 都被折抵，补 10 元升到月价 30，换月价 100：实付 max(10, min(10 + 720, 30)) = 30，
//     抵 30 × 29/30 = 29.00，应付 71.00（4e4d4249 追出 730，抵满 100、应付 0）。
func TestPlanChangeImportedUpgradeSurplusCappedAtOnePeriod(t *testing.T) {
	var renewals []legacyRow
	for i := 36; i >= 1; i-- {
		renewals = append(renewals, legacyRow{int64(37 - i), "renewal", "offset", "20.00", "", time.Duration(i)*30*day + day})
	}
	for _, tc := range []struct {
		name               string
		oldCents, newCents int64
		rows               []legacyRow
		paid, credit, due  string
	}{
		{"A 降档：折抵多出的已退回旧余额", 500, 100000, []legacyRow{
			{1, "new", "offset", "100.00", "", 31 * day},
			{2, "upgrade", "completed", "0", "", day},
		}, "5.00", "4.83", "995.17"},
		{"B 三年续费后补 10 元升级", 3000, 10000, append(renewals,
			legacyRow{100, "upgrade", "completed", "10.00", "", day},
		), "30.00", "29.00", "71.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLegacyChange(t, tc.oldCents, day, 29*day, tc.rows, tc.newCents)
			q, exp := c.quote(t)
			if d := q.CreditDetail; d == nil || !d.LegacyPaid || !d.Paid.Equal(dec(tc.paid)) {
				t.Fatalf("实付该按一期价封到 %s：credit=%s %+v", tc.paid, q.Credit, d)
			}
			mustEq(t, "报价抵扣", q.Credit, dec(tc.credit))
			mustEq(t, "报价应付", q.Total, dec(tc.due))
			if q.ExtendDays != 0 {
				t.Fatalf("没超过新价，不该折天数：extend_days=%d", q.ExtendDays)
			}
			o := c.place(t, exp)
			mustEq(t, "订单抵扣", o.ProrationCreditAmount, dec(tc.credit))
			mustEq(t, "订单总额", o.TotalAmount, dec(tc.due))
			mustEq(t, "订单应付", o.PayableAmount, dec(tc.due))
		})
	}
}

// PR #89 第三轮补审应改 1（Opus 对照 Xboard buyByPeriod）：升级这一期用户真正投进去的钱 = 原套餐在「升级单自己那个 period」
// 的价钱 − 这张单的优惠，上限按它取，不按订阅价格快照那一档、也不能不减优惠。那一档不在售时取 min(按月折算, 同一档最近一次
// 下架的价)：按月折算是在售各档「整档价 ÷ 月数」取最低、乘升级单那一档的月数，不截分（不看快照那档；第四、五轮补审，第 95 项
// 补定），同样减优惠；全无正价时只认升级单自己的实付。抵扣 = 上限 × 剩余比例，只在这里截一次分；报价明细的 paid 是上限截到分。
// 都是一张已折抵的新购 300 + 一张已完成的升级单，本期剩 29/30（年付那例除外），期望值手算：
//   - 全免券：月价 20、优惠 20，上限 0，实付 0（42eed497 按 20）；部分优惠：优惠 5，实付 15（42eed497 按 20）。
//   - 年付升级、快照月付：月价 10、年价 100，本期从 30 天前到 330 天后（剩 330/360），实付 min(300, 100) = 100，
//     抵 100 × 330/360 = 91.66（向下截到分；42eed497 按月价 10，抵 9.16）。
//   - 年档原价 300 已下架、月价 20：min(20 × 12, 300) = 240，实付 240、抵 232.00（6e372941 取最便宜整档 20）。
//   - 第五轮补审：年档原价 200（比 12 × 20 便宜）已下架、只剩月档 20：min(240, 200) = 200，抵 200 × 29/30 = 193.33
//     （be79dc9c 按月折算 240、抵 232.00，多抵 38.67）。全无正价（月档也下架）：只认自己付的 10。
//   - 第四轮补审 E1：月付升级、月档 20 已下架、只剩年档 200、快照年付：min(200 ÷ 12, 20) = 16.666…，抵 16.666… × 29/30
//     = 16.111…，截一次分 16.11，明细 paid 16.66（be79dc9c 先把上限截成 16.66 再折，抵 16.10；68218b57 退回快照年档、
//     6e372941 取最便宜整档，都是实付 200、抵 193.33）。季付升级、只剩年档 200：200 ÷ 12 × 3 = 50，抵 48.33。
//   - 折出来的也减优惠：年付升级没有年档、优惠 5，实付 240 − 5 = 235、抵 227.16；优惠 300、自己付了 2，上限 0，仍按自己付的 2、
//     抵 1.93（退回时不减优惠的话两例都会按 240 算）。
func TestPlanChangeImportedUpgradeCapFollowsUpgradeTier(t *testing.T) {
	// 月档下架、只剩年档 200，快照改成年付
	onlyYear200 := func(t *testing.T, c legacyChange) {
		c.oldTier(t, 20000, "year", 1, false)
		c.archiveOldTier(t, "month", 1)
		c.e.mustExec(t, c.ctx, `UPDATE subscriptions SET snapshot_interval = 'year', snapshot_interval_count = 1 WHERE id = ?`, c.sub.ID)
	}
	for _, tc := range []struct {
		name     string
		oldCents int64
		own      string // 升级单自己的实付
		period   string // 升级单的 period
		discount string
		start    time.Duration // 本期从 start 前到 end 后
		end      time.Duration
		setup    func(t *testing.T, c legacyChange)
		paid     string
		credit   string
	}{
		{"全免券升级：上限为 0", 2000, "0", "monthly", "20.00", day, 29 * day, nil, "0", "0"},
		{"部分优惠：一期价减优惠", 2000, "0", "monthly", "5.00", day, 29 * day, nil, "15.00", "14.50"},
		{"年付升级、快照月付：按年档", 1000, "0", "yearly", "0", 30 * day, 330 * day, func(t *testing.T, c legacyChange) {
			c.oldTier(t, 10000, "year", 1, false)
		}, "100.00", "91.66"},
		{"年档已下架：按在售月档折成一年", 2000, "0", "yearly", "0", day, 29 * day, func(t *testing.T, c legacyChange) {
			c.oldTier(t, 30000, "year", 1, true)
		}, "240.00", "232.00"},
		{"年档原价比按月折算便宜、已下架：取下架那档", 2000, "0", "yearly", "0", day, 29 * day, func(t *testing.T, c legacyChange) {
			c.oldTier(t, 20000, "year", 1, true)
		}, "200.00", "193.33"},
		{"E1 月付升级、月档已下架、只剩年档、快照年付：按月折算", 2000, "0", "monthly", "0", day, 29 * day, onlyYear200, "16.66", "16.11"},
		{"季付升级、只剩年档：按月折算三个月", 2000, "0", "quarterly", "0", day, 29 * day, onlyYear200, "50.00", "48.33"},
		// 第六轮补审：上限 200 ÷ 12 = 16.666… 比自己付的 20 少，按自己付的 20、不算认领的，抵 20 × 29/30 = 19.33
		{"自己付的 20 比按月折算的上限多：按自己付的", 2000, "20.00", "monthly", "0", day, 29 * day, onlyYear200, "20.00", "19.33"},
		// 第六轮补审阻塞（GPT PG18 实跑）：年档先 180、后来改成 0 并下架，最近一次是 0 元：min(240, 0) = 0，按自己付的 2，
		// 剩 21/30，抵 2 × 21/30 = 1.40（d81257a0 跳过 0 元取到 180，抵 126.00）
		{"最近一次下架的年档是 0 元、更早有过 180：上限 0", 2000, "2.00", "yearly", "0", 9 * day, 21 * day, func(t *testing.T, c legacyChange) {
			c.archivedTierAt(t, 18000, "year", 1, 60*day)
			c.archivedTierAt(t, 0, "year", 1, 30*day)
		}, "2.00", "1.40"},
		{"年档从来只有 0 元：上限 0", 2000, "2.00", "yearly", "0", day, 29 * day, func(t *testing.T, c legacyChange) {
			c.archivedTierAt(t, 0, "year", 1, 30*day)
		}, "2.00", "1.93"},
		{"年档缺失、折出来的也减优惠", 2000, "0", "yearly", "5.00", day, 29 * day, nil, "235.00", "227.16"},
		{"优惠超过折出来的价、自己付了 2：按自己付的", 2000, "2.00", "yearly", "300.00", day, 29 * day, nil, "2.00", "1.93"},
		{"全无正价：只认自己付的", 2000, "10.00", "monthly", "0", day, 29 * day, func(t *testing.T, c legacyChange) {
			c.archiveOldTier(t, "month", 1)
		}, "10.00", "9.66"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLegacyChange(t, tc.oldCents, tc.start, tc.end, []legacyRow{
				{1, "new", "offset", "300.00", "", 730 * day},
				{2, "upgrade", "completed", tc.own, "", 365 * day},
			}, 100000)
			c.upgradeTerms(t, tc.period, tc.discount)
			if tc.setup != nil {
				tc.setup(t, c)
			}
			q, exp := c.quote(t)
			paid := dec(tc.paid)
			chain := paid.GreaterThan(dec(tc.own))
			if d := q.CreditDetail; d == nil || !d.LegacyPaid || !d.Paid.Equal(paid) || d.Estimated != paid.IsPositive() || d.LegacyChain != chain {
				t.Fatalf("实付该是 %s（追出来的 %v）：credit=%s %+v", paid, chain, q.Credit, d)
			}
			mustEq(t, "报价抵扣", q.Credit, dec(tc.credit))
			o := c.place(t, exp)
			mustEq(t, "订单抵扣", o.ProrationCreditAmount, dec(tc.credit))
			mustEq(t, "订单应付", o.PayableAmount, dec("1000.00").Sub(dec(tc.credit)))
		})
	}
}

// 同一秒里的先后（PR #89 补审阻塞 2、第三轮应改 2）：Xboard 订单号自增，升级单折抵哪些单在它建单时就定了，又不许同时挂
// 两张未付单，所以按 (created_at, 旧系统订单号) 严格逐行认领：折抵单进池子，升级单收走池子（自己也被折抵就把「自己实付 +
// 收走的」放回池子），遇到要算的那张返回。原套餐月价 500，上限不起作用。
func TestPlanChangeImportedUpgradeSameSecond(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []legacyRow
		want string
	}{
		// t0 新购 100（offset）；t1 同一秒：升级 A（completed，0，旧号 20）收走 100、不再传；升级 B（offset，20，旧号 30）；
		// t2 升级 C（completed，0）只带 B 的 20。
		{"同一秒里先完成的那张收走之前的池子", []legacyRow{
			{1, "new", "offset", "100.00", "", 730 * day},
			{20, "upgrade", "completed", "0", "", 365 * day},
			{30, "upgrade", "offset", "20.00", "", 365 * day},
			{40, "upgrade", "completed", "0", "", 30 * day},
		}, "20.00"},
		// t0 新购 100（offset）；t1 同一秒：升级 A（completed，0，旧号 20）收走 100；续费 40（offset，旧号 25）在 A 之后建，
		// 归后面的升级 C（completed，0，旧号 30）：C = 40。
		{"同一秒里升级单之后的折抵单归下一张", []legacyRow{
			{1, "new", "offset", "100.00", "", 730 * day},
			{20, "upgrade", "completed", "0", "", 365 * day},
			{25, "renewal", "offset", "40.00", "", 365 * day},
			{30, "upgrade", "completed", "0", "", 365 * day},
		}, "40.00"},
		// 第三轮应改 2 少算那例：同一秒升级 #1（completed，0）、续费 #2（offset，110），要算的升级 #3 在之后的一秒：
		// #2 在 #1 之后建，只能归 #3，得 110（42eed497 把它交给这一秒最后一张升级单 #1，#3 得 0）。
		{"同一秒里升级单之后的折抵单不归它", []legacyRow{
			{1, "upgrade", "completed", "0", "", 365 * day},
			{2, "renewal", "offset", "110.00", "", 365 * day},
			{3, "upgrade", "completed", "0", "", 30 * day},
		}, "110.00"},
		// 第三轮应改 2 多算那例：同一秒续费 #1（offset，60）、升级 A #2（completed，0）、要算的升级 #3（completed，0）：
		// #1 归 A，#3 得 0（42eed497 偏向用户把 60 交给了 #3）。
		{"同一秒里先建的升级单收走之前的折抵单", []legacyRow{
			{1, "renewal", "offset", "60.00", "", 365 * day},
			{2, "upgrade", "completed", "0", "", 365 * day},
			{3, "upgrade", "completed", "0", "", 365 * day},
		}, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newLegacyChange(t, 50000, 10*day, hundredYears, tc.rows, 100000)
			q, _ := c.quote(t)
			if d := q.CreditDetail; d == nil || !d.LegacyPaid || !d.Paid.Equal(dec(tc.want)) {
				t.Fatalf("实付该是 %s：credit=%s %+v", tc.want, q.Credit, d)
			}
		})
	}
}

// PR #73 Opus 审查应改 1 的实测那一例：一张已折抵的新购单 100 元，最近一笔是已完成、总额与余额都为 0 的升级单；原套餐月价 20、
// 还剩 20/30 天，换到 1000 元。按第 95 项实付 = min(0 + 100, 20) = 20，抵 20 × 20/30 = 13.33（向下截到分），应付 986.67。
// （第 92 项的第一版按 100 算抵 66.66，多抵；32301422 当成付了 0 抵 0。）
func TestPlanChangeImportedOffsetFundedUpgradeTwentyOfThirty(t *testing.T) {
	c := newLegacyChange(t, 2000, 10*day, 20*day, []legacyRow{
		{1, "new", "offset", "100.00", "", 90 * day},
		{2, "upgrade", "completed", "0", "", 10 * day},
	}, 100000)
	q, exp := c.quote(t)
	if d := q.CreditDetail; d == nil || !d.Estimated || !d.LegacyPaid || !d.LegacyChain || !d.Paid.Equal(dec("20.00")) {
		t.Fatalf("该以一期价 20.00 为实付（追出来的）：credit=%s %+v", q.Credit, d)
	}
	mustEq(t, "报价抵扣", q.Credit, dec("13.33"))
	mustEq(t, "报价应付", q.Total, dec("986.67"))
	o := c.place(t, exp)
	mustEq(t, "订单抵扣", o.ProrationCreditAmount, dec("13.33"))
	if !o.CreditEstimated {
		t.Fatal("按旧单实付折的抵扣要标 credit_estimated")
	}
}

// 换套餐取「最近一笔」的口径（Opus 审查建议 2）：按 paid_at，同一时刻取旧系统订单号大的那笔；已折抵（offset）的单哪怕更晚
// 也不当最近一笔（它的钱已经算进了折抵它的那张升级单）。
func TestPlanChangeImportedLatestLegacyPick(t *testing.T) {
	c := newLegacyChange(t, 2000, 10*day, hundredYears, []legacyRow{
		{2, "renewal", "completed", "50.00", "", 60 * day}, // 同一时刻订单号大的：这一笔
		{1, "renewal", "completed", "30.00", "", 60 * day},
		{3, "new", "offset", "900.00", "", 30 * day}, // 更晚但已折抵
	}, 100000)
	q, _ := c.quote(t)
	if d := q.CreditDetail; d == nil || !d.LegacyPaid || !d.Paid.Equal(dec("50.00")) {
		t.Fatalf("最近一笔该是同一时刻订单号大的 50.00：credit=%s %+v", q.Credit, d)
	}
}

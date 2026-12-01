package service

// 没记段的存量单（00203 之前履约、回填恢复不了）怎么估位置（兼容口径，C2f 第三、四轮审查）。期望值按真实发生的段手算；
// 估法修不全的，按「分不清时宁可多退、逐单不超过实付」（协调线程 12-01 定）写成多退的那个数，注释里写真实应退。

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// estScene 是一个买了节点的用户：buy 按给定月价买一个月，返回订单、履约时刻与买完后的授权到期。
type estScene struct {
	e   *env
	ctx context.Context
	cat *catalogsvc.Service
	f   nodeSaleFixture
	u   uuid.UUID
}

func newEstScene(t *testing.T, name string) estScene {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, name)
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	return estScene{e, ctx, cat, f, u}
}

func (s estScene) buy(t *testing.T, amount, ref string) (uuid.UUID, time.Time, time.Time) {
	t.Helper()
	s.e.setMonthPrice(t, s.ctx, s.f, amount)
	o := s.e.buyNode(t, s.ctx, s.u, s.f.month, ref).OrderID
	return o, s.e.fulfilledAt(t, s.ctx, o), s.e.grantEndOf(t, s.ctx, s.f.node, s.u)
}

func (s estScene) gift(t *testing.T, to time.Time) {
	t.Helper()
	if _, err := s.e.subs.CreateNodeGrant(s.ctx, subsvc.NodeGrantInput{NodeID: s.f.node, UserID: s.u, ExpiresAt: &to}); err != nil {
		t.Fatal(err)
	}
}

// ceilDays 是 d 按天向上取整（与退款的剩余天数同口径，独立算一遍）。
func ceilDays(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64((d + 24*time.Hour - 1) / (24 * time.Hour))
}

// 没记段的单按它在购买先后里的位置估（第四轮审查）：订单开的授权上的第一张从履约时刻起，其余每一串没记段的从紧跟在后面那段记了段的
// 起点（没有就是授权到期）按日历往回排。e1a15028 上送的授权上所有没记段的单共用一个锚、订单开的授权一律往后接、往回排的长度按履约
// 时刻起算，各例在它上面的实退写在注释里。
func TestNodeSalesEstimatePlacementPG(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, s estScene) (now time.Time, want decimal.Decimal)
	}{
		// GPT：送到 G → 月 13（没记段）→ 月 71（记了段）→ 月 29（没记段）。71 那段开始后 1 小时删：13 用完，71、29 全退。
		// 改前 29 被挪到 71 前面、算成用完，退 71。
		{"送后旧新旧_71开始后", func(t *testing.T, s estScene) (time.Time, decimal.Decimal) {
			g := time.Now().AddDate(0, 1, 0)
			s.gift(t, g)
			a, _, _ := s.buy(t, "13", "a")
			s.buy(t, "71", "b")
			c, _, _ := s.buy(t, "29", "c")
			s.e.dropPeriods(t, s.ctx, a, c)
			return g.AddDate(0, 1, 0).Add(time.Hour), dec("100")
		}},
		// Opus Q2b：送 → A 10（没记段）→ B 37（记了段）→ C 91（没记段）。B 开始后 1 天多删：A 用完、B 按剩余天数、C 全退。改前退 35.67。
		{"送后旧新旧_B用了一天", func(t *testing.T, s estScene) (time.Time, decimal.Decimal) {
			s.gift(t, time.Now().AddDate(0, 1, 0))
			a, _, eA := s.buy(t, "10", "a")
			_, _, eB := s.buy(t, "37", "b")
			c, _, _ := s.buy(t, "91", "c")
			s.e.dropPeriods(t, s.ctx, a, c)
			now := eA.Add(25 * time.Hour)
			return now, money.MulRatio(dec("37"), ceilDays(eB.Sub(now)), spanDays(eA, eB)).Add(dec("91"))
		}},
		// Opus Q4：送到 G → A 10、B 37（都没记段）→ C 91（记了段）。A 的真实段 [G, G+1 月) 第 10 天删。
		// e1a15028 上往回排的长度按履约时刻起算、与日历差一两天，退 133.8（少 0.97）。真实应退 10 × (dA − 10)/dA + 128。
		// A、B 这一串按贪心分（见 runDays）：总天数 = 到 C 的起点剩的天数 + 1（单数 − 1），分母都取月最短 28 天，37 元那张先分满
		// 28 天、退 37，A 分剩下的（不超过 28 天），按多退口径（2026-12 跑时 135.85，a8302511 上分母按往回推出的那一期，135.09）。
		{"送后两旧一新_按多退口径", func(t *testing.T, s estScene) (time.Time, decimal.Decimal) {
			g := time.Now().AddDate(0, 1, 0)
			s.gift(t, g)
			a, _, _ := s.buy(t, "10", "a")
			b, _, eB := s.buy(t, "37", "b")
			s.buy(t, "91", "c")
			s.e.dropPeriods(t, s.ctx, a, b)
			now := g.Add(10 * 24 * time.Hour)
			budget := ceilDays(eB.Sub(now)) + 1
			gB := min(28, budget)
			return now, money.MulRatio(dec("37"), gB, 28).Add(money.MulRatio(dec("10"), min(28, budget-gB), 28)).Add(dec("91"))
		}},
		// Opus P4：月 A → 后台延长 3 个月 → 月 B（都没记段）。B 真实从延长后的到期起，在 A 末 + 1 月 + 1 天删：B 一天没用，退 10。
		// 改前 B 接在 A 后面、算成用完，退 0。
		{"旧单延长旧单", func(t *testing.T, s estScene) (time.Time, decimal.Decimal) {
			a, _, eA := s.buy(t, "10", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, eA.AddDate(0, 3, 0))
			b, _, _ := s.buy(t, "10", "b")
			s.e.dropPeriods(t, s.ctx, a, b)
			return eA.AddDate(0, 1, 0).Add(24 * time.Hour), dec("10")
		}},
		// 夹在两段记了段之间：月 A 10（记了段）→ 后台延长 3 个月 → 月 B 10（没记段）→ 月 C 10（记了段）。B 真实从延长后的到期起，
		// 在 A 末 + 1 月 + 1 天删：B、C 都一天没用，退 20。从 C 的起点往回排；改前 B 接在 A 后面、算成用完，退 10。
		{"记段延长旧单记段", func(t *testing.T, s estScene) (time.Time, decimal.Decimal) {
			_, _, eA := s.buy(t, "10", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, eA.AddDate(0, 3, 0))
			b, _, _ := s.buy(t, "10", "b")
			s.buy(t, "10", "c")
			s.e.dropPeriods(t, s.ctx, b)
			return eA.AddDate(0, 1, 0).Add(24 * time.Hour), dec("20")
		}},
		// Opus Q1：A 1 元（记了段）→ 后台改短到付款后 1 天 → B 100 元（没记段，真实从改短后的到期起）。B 付款后 1 小时删。
		// 真实应退 100.03（A 剩不到 1 天）；估出的 B 不截 A，A 按自己的段退满 1 元，合计 101，多退 0.97、不超过 A 的实付。改前退 4.22。
		{"记段改短后旧单_按多退口径", func(t *testing.T, s estScene) (time.Time, decimal.Decimal) {
			_, fA, eA := s.buy(t, "1", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, fA.Add(24*time.Hour))
			b, fB, _ := s.buy(t, "100", "b")
			s.e.dropPeriods(t, s.ctx, b)
			now := fB.Add(time.Hour)
			dA := spanDays(fA, eA)
			return now, money.MulRatio(dec("1"), min(ceilDays(eA.Sub(now)), dA), dA).Add(dec("100"))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newEstScene(t, "估位置"+c.name)
			now, want := c.run(t, s)
			s.e.svc.now = func() time.Time { return now }
			got, p := s.e.refundOf(t, s.ctx, s.f.node, s.u)
			mustEq(t, c.name, got, want)
			if p.PaidGrants != 1 {
				t.Fatalf("还有没用完的付费段，应算有效的付费授权：%+v", p)
			}
		})
	}
}

// 估出的段不截别的段（C2f 第三轮审查阻塞 1、第四轮应改 3）。前三例是第三轮的反例，现在靠估位置的规则修对（撤掉「不截」仍对）；
// 最后一例只有「不截」才不少退：估出的段往回排时可能落进前面记了段的段里，拿它去截会把真实付过钱的段截掉。
func TestNodeSalesEstimateDoesNotCutRecordedPG(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (now time.Time, want decimal.Decimal)
	}{
		// GPT：月 10（没记段）→ 后台延长 4 个月 → 月 37（记了段，从延长后的到期起）→ 再延长到 8 个月 → 月 91（没记段）。
		// 在 37 那段开始前 1 小时删：37 一天没用、91 实际在最后也没开始，应退 128；修之前 91 估在第一张之后、截空了 37，退 0。
		{"延长后买记段再延长买没记段", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (time.Time, decimal.Decimal) {
			o1 := e.buyNode(t, ctx, u, f.month, "gpt-1").OrderID
			start := e.fulfilledAt(t, ctx, o1)
			e.setGrantEnd(t, ctx, f.node, u, start.AddDate(0, 4, 0))
			e.setMonthPrice(t, ctx, f, "37")
			e.buyNode(t, ctx, u, f.month, "gpt-2")
			e.setGrantEnd(t, ctx, f.node, u, start.AddDate(0, 8, 0))
			e.setMonthPrice(t, ctx, f, "91")
			o3 := e.buyNode(t, ctx, u, f.month, "gpt-3").OrderID
			e.dropPeriods(t, ctx, o1, o3)
			return start.AddDate(0, 4, 0).Add(-time.Hour), dec("128")
		}},
		// Opus P1：月 A 10（记了段）→ 续月 B 10（没记段）→ B 付款后 1 小时删：两段都没开始用，应退 20；修之前 B 估在付款时刻、截空了 A，退 10。
		{"记段之后续没记段", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (time.Time, decimal.Decimal) {
			e.buyNode(t, ctx, u, f.month, "p1-1")
			b := e.buyNode(t, ctx, u, f.month, "p1-2").OrderID
			e.dropPeriods(t, ctx, b)
			return e.fulfilledAt(t, ctx, b).Add(time.Hour), dec("20")
		}},
		// Opus P2：后台送一个月 → 买 A 10（没记段）→ 买 B 10（记了段）：都还没开始用，应退 20；修之前 A 从授权到期往前排、与 B 重叠，退 10.96。
		{"送之后没记段再记段", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (time.Time, decimal.Decimal) {
			giftEnd := time.Now().AddDate(0, 1, 0)
			if _, err := e.subs.CreateNodeGrant(ctx, subsvc.NodeGrantInput{NodeID: f.node, UserID: u, ExpiresAt: &giftEnd}); err != nil {
				t.Fatal(err)
			}
			a := e.buyNode(t, ctx, u, f.month, "p2-1").OrderID
			b := e.buyNode(t, ctx, u, f.month, "p2-2").OrderID
			e.dropPeriods(t, ctx, a)
			return e.fulfilledAt(t, ctx, b).Add(time.Hour), dec("20")
		}},
		// 月 A 100（记了段）→ 续月 B 1（没记段，真实接在 A 后）→ 后台改短到 A 末 + 5 天。B 付款后 1 小时删：真实应退 100 + 1 × 5 ÷ dB = 100.16。
		// B 从改短后的到期往回排、起点落在 A 里：拿 B 截 A 只退 17.12；不截时 A 全退、B 按自己的段全退，合计 101（多退 0.84，不超过 B 的实付）。
		{"记段续旧单再改短_按多退口径", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (time.Time, decimal.Decimal) {
			e.setMonthPrice(t, ctx, f, "100")
			e.buyNode(t, ctx, u, f.month, "nc-1")
			eA := e.grantEndOf(t, ctx, f.node, u)
			e.setMonthPrice(t, ctx, f, "1")
			b := e.buyNode(t, ctx, u, f.month, "nc-2").OrderID
			e.setGrantEnd(t, ctx, f.node, u, eA.Add(5*24*time.Hour))
			e.dropPeriods(t, ctx, b)
			return e.fulfilledAt(t, ctx, b).Add(time.Hour), dec("101")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			cat := nodeShopEnv(t, e)
			e.mkPayProvider(t, ctx, "epay-ns")
			f := mkNodeSale(t, e, ctx, cat, "估算不截"+c.name)
			u := e.mkUser(t, ctx)
			e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
			now, want := c.run(t, e, ctx, f, u)
			e.svc.now = func() time.Time { return now }
			got, p := e.refundOf(t, ctx, f.node, u)
			mustEq(t, c.name, got, want)
			if p.PaidGrants != 1 {
				t.Fatalf("还有没用完的付费段，应算有效的付费授权：%+v", p)
			}
			e.mustServerDeleteSold(t, ctx, cat, f)
		})
	}
}

// 没记段、实付为正的单，估出的段终点在授权现在的到期之前，仍算有效的付费授权（C2f 第三轮审查应改 2，协调线程定保守挡）：
// 到期之前那段时间分不清是送的还是付费的。月 A（没记段，订单开的授权从履约时刻起估）→ 后台延长 3 个月 → A 估出的段用完后 1 天删：
// 退 0，但 PaidGrants = 1、删服务器 409。去掉这条判断时估出的段用完就不算，删服务器被放行。
func TestServerDeleteUnrecordedUsedUpEstimatePG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "估出的段用完")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	a := e.buyNode(t, ctx, u, f.month, "p4-1").OrderID
	start := e.fulfilledAt(t, ctx, a)
	e.setGrantEnd(t, ctx, f.node, u, e.grantEndOf(t, ctx, f.node, u).AddDate(0, 3, 0))
	e.dropPeriods(t, ctx, a)
	aEnd := subsvc.PeriodEndFor(start, subsvc.PriceSnapshot{Interval: "month", IntervalCount: 1})
	e.svc.now = func() time.Time { return aEnd.Add(24 * time.Hour) }
	got, p := e.refundOf(t, ctx, f.node, u)
	mustEq(t, "估出的段用完了", got, dec("0"))
	if p.PaidGrants != 1 {
		t.Fatalf("估出的段终点在授权到期之前，应保守算作有效的付费授权：%+v", p)
	}
	e.mustServerDeleteSold(t, ctx, cat, f)
}

// 一串连着、往回排的没记段的单按贪心分剩余时间（C2f 第五轮审查阻塞，协调线程 12-01 定，照 Opus 的原型）：后台改短改进了后面那张，
// 它按整一期往回推的起点比真实的早，前面那张再跟着往回推，整串落进已经过去的时间里、算成用完，少退。现在这串的总剩余天数 =
// 从现在到这串的终点（与到期里早的）的天数向上取整，再加「这串里实付为正的单数 − 1」（每张单的剩余天数各自向上取整，合起来最多比
// 总时长多这么多），按每天单价从高到低分给各单；分母取这个周期在日历上最短的长度（月 28 天，第六轮双审阻塞 1），每张不超过它。
//
// 日期固定在明年 5 月起（5 月 31 天、6 月 30 天，与闰年无关）。每例先拿完整记录核对手算的真实应退，
// 再删掉段、按估算退，期望值是贪心的结果（按多退口径），且不少于真实应退；删节点后账本里退的就是它、账本不漂移。
// 0ab8334c 上整串往回排、a8302511 上分母按往回推出的那一期，两处的实退写在注释里。
func TestNodeSalesEstimateRunGreedyPG(t *testing.T) {
	g := time.Date(time.Now().Year()+1, 5, 1, 12, 0, 0, 0, time.UTC)
	may := func(d int) time.Time { return g.AddDate(0, 0, d-1) }
	jun := func(d int) time.Time { return g.AddDate(0, 1, d-1) }
	type out struct {
		now         time.Time
		truth, want decimal.Decimal
		drop        []uuid.UUID
	}
	cases := []struct {
		name string
		run  func(t *testing.T, s estScene) out
	}{
		// GPT：送到 5/1 → 月 100 [5/1, 6/1) → 月 1 [6/1, 7/1) → 改短到 6/6，5/1 后 1 小时删。真实：100 全退、1 元剩 5 天，100.16。
		// 估算：总剩余 36 + 1 = 37 天，分母都是 28，100 元先分 28 天、1 元分 9 天，100 + 0.32。
		// 0ab8334c 上 100 元只剩 5 天，退 16.66 + 1 = 17.66；a8302511 上分母 30、31，100.22。
		{"送后两旧改短进第二张_GPT_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, g)
			a, _, _ := s.buy(t, "100", "a")
			b, _, _ := s.buy(t, "1", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, jun(6))
			return out{g.Add(time.Hour), dec("100.16"), dec("100.32"), []uuid.UUID{a, b}}
		}},
		// GPT：同上，但 100 元那单之后到期改成 8/1 → 7/1 → 9/1，再买 1 元 [9/1, 10/1)，之后改成 6/6 → 6/11 → 6/6。
		// 真实：1 元那段整段在到期之后，退 100。估算与上一例相同，100.32。0ab8334c 上 17.66，a8302511 上 100.22。
		{"多次延长改短交错_GPT_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, g)
			a, _, _ := s.buy(t, "100", "a")
			for _, to := range []time.Time{g.AddDate(0, 3, 0), g.AddDate(0, 2, 0), g.AddDate(0, 4, 0)} {
				s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, to)
			}
			b, _, _ := s.buy(t, "1", "b")
			for _, to := range []time.Time{jun(6), jun(11), jun(6)} {
				s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, to)
			}
			return out{g.Add(time.Hour), dec("100"), dec("100.32"), []uuid.UUID{a, b}}
		}},
		// Opus S1：送到 5/1 → 91 [5/1, 6/1) → 1 [6/1, 7/1) → 改短到 6/6，5/11 删。真实：91 × 21/31 = 61.64，1 × 5/30 = 0.16，61.80。
		// 估算：总剩余 26 + 1 = 27 天，91 元那张先分 27 天，91 × 27/28 = 87.75。0ab8334c 上 0.83，a8302511 上分母 30，81.90。
		{"S1_送后两旧改短进第二张_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, g)
			a, _, _ := s.buy(t, "91", "a")
			b, _, _ := s.buy(t, "1", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, jun(6))
			return out{may(11), dec("61.80"), dec("87.75"), []uuid.UUID{a, b}}
		}},
		// Opus S3：送到 5/1 → 91 [5/1, 6/1) → 改短到 5/11 → 1 [5/11, 6/11) → 改短到 5/16 → 10（记了段）[5/16, 6/16)，5/2 删。
		// 真实：91 × 9/31 = 26.41，1 × 5/31 = 0.16，10 全退，36.57。估算：这串锚在 5/16，总剩余 14 + 1 = 15 天，
		// 91 元那张分 15 天，91 × 15/28 = 48.75，加 10，58.75。0ab8334c 上 10.46，a8302511 上分母 31，54.03。
		{"S3_两次改短后记段_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, g)
			a, _, _ := s.buy(t, "91", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, may(11))
			b, _, _ := s.buy(t, "1", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, may(16))
			s.buy(t, "10", "c")
			return out{may(2), dec("36.57"), dec("58.75"), []uuid.UUID{a, b}}
		}},
		// Opus S4：送到 5/1 → 91 [5/1, 6/1) → 延长到 6/11 → 1 [6/11, 7/11) → 改短到 6/16，5/21 删。
		// 真实：91 × 11/31 = 32.29，1 × 5/30 = 0.16，32.45。估算：总剩余 26 + 1 = 27 天，91 × 27/28 = 87.75。
		// 0ab8334c 上 0.83，a8302511 上 81.90。
		{"S4_延长后改短_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, g)
			a, _, _ := s.buy(t, "91", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, jun(11))
			b, _, _ := s.buy(t, "1", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, jun(16))
			return out{may(21), dec("32.45"), dec("87.75"), []uuid.UUID{a, b}}
		}},
		// 改短落在一天中间（取整边界）：送到 5/1 → 10 [5/1, 6/1) → 20 [6/1, 7/1) → 改短到 6/1 18:00，6/1 6:00 删。
		// 真实：两张各剩 6 小时、各按 1 天，10 × 1/31 = 0.32，20 × 1/30 = 0.66，0.98。这串总共只剩 12 小时、向上取整 1 天，
		// 不加「单数 − 1」只能分给每天单价高的 20 元那张 1 天，20 × 1/28 = 0.71，少退；加上是 2 天，20 × 2/28 = 1.42。
		{"改短落在一天中间_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, g)
			a, _, _ := s.buy(t, "10", "a")
			b, _, _ := s.buy(t, "20", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, jun(1).Add(6*time.Hour))
			return out{jun(1).Add(-6 * time.Hour), dec("0.98"), dec("1.42"), []uuid.UUID{a, b}}
		}},
		// Opus S2（订单开的授权，0ab8334c 新引入）：X0 10 → X1 91 → X2 1（都没记段）→ 改短到 X1 末 + 5 天，X1 的真实段第 10 天删。
		// 真实：91 × (d1 − 10)/d1 + 1 × 5/d2。估算：X0 从履约时刻起、已用完；X1、X2 从改短后的到期往回排，总剩余 (d1 − 5) + 1 天，
		// 91 元那张先分，分母都是月最短 28 天。日期跟着今天走，期望按日历算。0ab8334c 上 0.83 左右。
		{"S2_订单开的三旧改短进第三张_按多退口径", func(t *testing.T, s estScene) out {
			x0, _, e0 := s.buy(t, "10", "x0")
			x1, _, e1 := s.buy(t, "91", "x1")
			x2, _, e2 := s.buy(t, "1", "x2")
			end := e1.Add(5 * 24 * time.Hour)
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, end)
			now := e0.Add(10 * 24 * time.Hour)
			d1, d2 := spanDays(e0, e1), spanDays(e1, e2)
			truth := money.MulRatio(dec("91"), d1-10, d1).Add(money.MulRatio(dec("1"), 5, d2))
			budget := d1 - 5 + 1
			g1 := min(28, budget)
			g2 := min(28, budget-g1)
			want := money.MulRatio(dec("91"), g1, 28).Add(money.MulRatio(dec("1"), g2, 28))
			return out{now, truth, want, []uuid.UUID{x0, x1, x2}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newEstScene(t, "贪心"+c.name)
			o := c.run(t, s)
			s.e.svc.now = func() time.Time { return o.now }
			full, _ := s.e.refundOf(t, s.ctx, s.f.node, s.u)
			mustEq(t, c.name+"：完整记录下的真实应退（核对手算）", full, o.truth)
			s.e.dropPeriods(t, s.ctx, o.drop...)
			got, p := s.e.refundOf(t, s.ctx, s.f.node, s.u)
			mustEq(t, c.name+"：按多退口径估", got, o.want)
			if got.LessThan(o.truth) {
				t.Fatalf("估算少退：%s < 真实 %s", got, o.truth)
			}
			if p.PaidGrants != 1 {
				t.Fatalf("还有没用完的付费段，应算有效的付费授权：%+v", p)
			}
			if _, err := s.e.svc.WindDownNodeSales(s.ctx, s.f.node, "贪心", got); err != nil {
				t.Fatal(err)
			}
			mustEq(t, c.name+"：账本里退的", s.e.nodeRefunded(t, s.ctx, s.u), o.want)
			if drift, err := s.e.ledger.CheckDrift(s.ctx); err != nil || drift.Count != 0 {
				t.Fatalf("账本漂移：%+v %v", drift, err)
			}
		})
	}
}

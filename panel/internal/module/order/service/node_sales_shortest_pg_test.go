package service

// 往回排的没记段的单，分母取这个周期在日历上最短的长度，这一串最晚能数到哪儿从这串所有段的 until 取（C2f 第六轮双审阻塞 1、2、建议）。
// 往回推出的那一期可能比真实的长（往回落进 31 天的月、真实是 28 天的二月），每天单价被算低，少退；这串最后一张是 0 元的单时，
// 只从实付为正的单里取终点会把这串的终点提前，前面付过钱的单算成用完。

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// estYear 是明年起第一个平年：各例的日期落在它的 1 到 4 月，二月 28 天，真实应退与期望值都是定数。
func estYear() int {
	y := time.Now().Year() + 1
	for y%4 == 0 {
		y++
	}
	return y
}

// a8302511 上分母按 PeriodStartFor 往回推出的那一期、终点只从实付为正的单里取，各例在它上面的实退写在注释里。
// 每例先拿完整记录核对独立手算的真实应退，再删掉段、按估算退：期望值按多退口径，不少于真实应退，逐单不超过实付（合计不超过实付总和）；
// 删节点后账本里退的就是它、账本不漂移。
func TestNodeSalesEstimateShortestPeriodPG(t *testing.T) {
	y := estYear()
	at := func(m time.Month, d int) time.Time { return time.Date(y, m, d, 12, 0, 0, 0, time.UTC) }
	type out struct {
		now         time.Time
		truth, want decimal.Decimal
		paidSum     decimal.Decimal
		drop        []uuid.UUID
	}
	cases := []struct {
		name string
		run  func(t *testing.T, s estScene) out
	}{
		// GPT：送到 2/1 → 月 100 [2/1, 3/1) → 改短到 2/20，2/10 删。真实 100 × 10/28 = 35.71。
		// 估算 [1/20, 2/20)，分母取月最短 28，剩 10 天，35.71。改前分母 31，32.25（少退）。
		{"单旧月改短_GPT", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.February, 1))
			a, _, _ := s.buy(t, "100", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 20))
			return out{at(time.February, 10), dec("35.71"), dec("35.71"), dec("100"), []uuid.UUID{a}}
		}},
		// GPT：送到 2/1 → 100 [2/1, 3/1) → 1 [3/1, 4/1) → 改短到 2/25，2/10 删。真实 100 × 15/28 = 53.57，1 元整段被拿走。
		// 估算：这串剩 15 + 1 = 16 天，100 元先分，100 × 16/28 = 57.14（按多退口径）。改前分母 31，51.61（少退）。
		{"连续两旧改短到第一张_GPT_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.February, 1))
			a, _, _ := s.buy(t, "100", "a")
			b, _, _ := s.buy(t, "1", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 25))
			return out{at(time.February, 10), dec("53.57"), dec("57.14"), dec("101"), []uuid.UUID{a, b}}
		}},
		// GPT：送到 1/1 → 10（记段）[1/1, 2/1) → 100（没记段）[2/1, 3/1) → 改短到 2/20 → 1（记段）[2/20, 3/20)
		// → 0.01（没记段）[3/20, 4/20) → 改短到 3/25，2/10 删。真实 0 + 100 × 10/28 + 1 + 0.01 × 5/31（截成 0）= 36.71。
		// 估算：100 元从 1 元那段的起点 2/20 往回排、剩 10 天，35.71；0.01 从 3/25 往回排、剩 43 天，分满 28 天退 0.01；合计 36.72。
		// 改前 100 元分母 31，33.26（少退）。
		{"记旧记旧混排_GPT_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.January, 1))
			s.buy(t, "10", "known0")
			a, _, _ := s.buy(t, "100", "oldA")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 20))
			s.buy(t, "1", "knownB")
			c, _, _ := s.buy(t, "0.01", "oldC")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.March, 25))
			return out{at(time.February, 10), dec("36.71"), dec("36.72"), dec("111.01"), []uuid.UUID{a, c}}
		}},
		// GPT：订单开的授权：首单 10（从今天起一个月）→ 改到期到 2/1 → 100 [2/1, 3/1) → 改短到 2/20 → 延长到 2/22，2/10 删。
		// 真实：首单用完，100 × 12/28 = 42.85。估算：首单从履约时刻起、用完；100 元从 2/22 往回排、剩 12 天，42.85。改前分母 31，38.70。
		{"订单开授权改短再延长_GPT", func(t *testing.T, s estScene) out {
			first, _, _ := s.buy(t, "10", "first")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 1))
			a, _, _ := s.buy(t, "100", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 20))
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 22))
			return out{at(time.February, 10), dec("42.85"), dec("42.85"), dec("110"), []uuid.UUID{first, a}}
		}},
		// Opus U1：送到 2/1 → 91 [2/1, 3/1) → 改短到 2/28，2/10 删。真实 91 × 18/28 = 58.50。改前分母 31，52.83。
		{"U1_旧月改短到二月末", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.February, 1))
			a, _, _ := s.buy(t, "91", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 28))
			return out{at(time.February, 10), dec("58.50"), dec("58.50"), dec("91"), []uuid.UUID{a}}
		}},
		// Opus U2：同上，改短前再买一张 1 元 [3/1, 4/1)，被改短整段拿走。真实 58.50。估算：这串剩 18 + 1 = 19 天，91 元先分，
		// 91 × 19/28 = 61.75（按多退口径）。改前分母 31，55.77（少退）。
		{"U2_两旧改短拿走第二张_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.February, 1))
			a, _, _ := s.buy(t, "91", "a")
			b, _, _ := s.buy(t, "1", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 28))
			return out{at(time.February, 10), dec("58.50"), dec("61.75"), dec("92"), []uuid.UUID{a, b}}
		}},
		// Opus U6（阻塞 2）：送到 1/1 → 91 [1/1, 2/1) → 0 元 [2/1, 3/1) → 改短到 2/6，1/11 删。真实 91 × 21/31 = 61.64。
		// 估算：0 元那张 [1/6, 2/6)、91 元 [12/6, 1/6)，这串终点 2/6、剩 26 天，91 × 26/28 = 84.50（按多退口径）。
		// 改前终点只从实付为正的单里取（1/6），算成用完，退 0。
		{"U6_最后一张0元_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.January, 1))
			a, _, _ := s.buy(t, "91", "a")
			b, _, _ := s.buy(t, "1", "b")
			// 产品路径造不出 0 元节点单（不能用券、价格 CHECK > 0、waived 只给升级单），这里直接改单，是防御用
			s.e.mustExec(t, s.ctx, `UPDATE orders SET discount_amount = subtotal_amount, total_amount = 0, balance_applied = 0, payable_amount = 0, paid_amount = 0 WHERE id = ?`, b)
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.February, 6))
			return out{at(time.January, 11), dec("61.64"), dec("84.50"), dec("91"), []uuid.UUID{a, b}}
		}},
		// 季付（Opus 阻塞 1 的季度版）：送到 2/1 → 季 27 [2/1, 5/1) 89 天 → 改短到 4/20，2/10 删。真实 27 × 69/89 = 20.93。
		// 估算 [1/20, 4/20)，分母取季最短 89，20.93。改前分母 90，20.70（少退）。
		{"季付改短", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.February, 1))
			a := s.e.buyNode(t, s.ctx, s.u, s.f.quarter, "q").OrderID
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.April, 20))
			return out{at(time.February, 10), dec("20.93"), dec("20.93"), dec("27"), []uuid.UUID{a}}
		}},
		// 一串被后买、记了段的单截过（建议：守住终点用 until 不用 end）：送到 1/1 → 91（没记段）[1/1, 2/1) → 10（记段）[2/1, 3/1)
		// → 改短到 1/20 → 1（记段）[1/20, 2/20)，1/12 删。真实：91 被截到 1/20、剩 8 天，91 × 8/31 = 23.48；10 元整段被拿走；1 元全退；24.48。
		// 估算：91 元从 10 元那段的起点 2/1 往回排 [1/1, 2/1)，被 1 元那段截到 1/20，剩 8 天，91 × 8/28 = 26.00，合计 27.00。
		// 终点改用 end（2/1）会数到 20 天，66.00。改前分母 31，24.48。
		{"一串被后买的记段截过_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.January, 1))
			a, _, _ := s.buy(t, "91", "a")
			s.buy(t, "10", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.January, 20))
			s.buy(t, "1", "c")
			return out{at(time.January, 12), dec("24.48"), dec("27.00"), dec("102"), []uuid.UUID{a}}
		}},
		// GPT 另三例。延长多月：送到 1/1 → 100 [1/1, 2/1) → 延长到 4/1，2/10 删：真实 0；估算 [3/1, 4/1)、剩 50 天，
		// 分满 28 天退 100，不超过实付（按多退口径）。
		{"延长多月逐单封顶_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.January, 1))
			a, _, _ := s.buy(t, "100", "a")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.April, 1))
			return out{at(time.February, 10), dec("0"), dec("100"), dec("100"), []uuid.UUID{a}}
		}},
		// 送到 2/1 → 100 [2/1, 3/1) → 100 [3/1, 4/1) → 改短到 3/3，2/20 删。真实 100 × 9/28 + 100 × 2/31 = 38.59。
		// 估算：这串剩 11 + 1 = 12 天，单价相同、后买的先分，100 × 12/28 = 42.85（按多退口径）。
		{"同价两旧跨月_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.February, 1))
			a, _, _ := s.buy(t, "100", "a")
			b, _, _ := s.buy(t, "100", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.March, 3))
			return out{at(time.February, 20), dec("38.59"), dec("42.85"), dec("200"), []uuid.UUID{a, b}}
		}},
		// 送到 2/1 → 31 [2/1, 3/1) → 28 [3/1, 4/1) → 改短到 3/3，2/20 删。真实 31 × 9/28 + 28 × 2/31 = 11.76。
		// 估算：分母都是 28，31 元那张每天单价高、先分 12 天，31 × 12/28 = 13.28（按多退口径）。改前分母 31、28，
		// 单价相同、后买的 28 元先分，12.00。
		{"单价高的先分_按多退口径", func(t *testing.T, s estScene) out {
			s.gift(t, at(time.February, 1))
			a, _, _ := s.buy(t, "31", "a")
			b, _, _ := s.buy(t, "28", "b")
			s.e.setGrantEnd(t, s.ctx, s.f.node, s.u, at(time.March, 3))
			return out{at(time.February, 20), dec("11.76"), dec("13.28"), dec("59"), []uuid.UUID{a, b}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newEstScene(t, "最短周期"+c.name)
			o := c.run(t, s)
			s.e.svc.now = func() time.Time { return o.now }
			full, _ := s.e.refundOf(t, s.ctx, s.f.node, s.u)
			mustEq(t, c.name+"：完整记录下的真实应退（核对手算）", full, o.truth)
			s.e.dropPeriods(t, s.ctx, o.drop...)
			got, p := s.e.refundOf(t, s.ctx, s.f.node, s.u)
			mustEq(t, c.name+"：按多退口径估", got, o.want)
			if got.LessThan(o.truth) || got.GreaterThan(o.paidSum) {
				t.Fatalf("估算 %s 应在真实应退 %s 与实付合计 %s 之间", got, o.truth, o.paidSum)
			}
			if p.PaidGrants != 1 {
				t.Fatalf("还有没用完的付费段，应算有效的付费授权：%+v", p)
			}
			if _, err := s.e.svc.WindDownNodeSales(s.ctx, s.f.node, "最短周期", got); err != nil {
				t.Fatal(err)
			}
			mustEq(t, c.name+"：账本里退的", s.e.nodeRefunded(t, s.ctx, s.u), o.want)
			if drift, err := s.e.ledger.CheckDrift(s.ctx); err != nil || drift.Count != 0 {
				t.Fatalf("账本漂移：%+v %v", drift, err)
			}
		})
	}
}

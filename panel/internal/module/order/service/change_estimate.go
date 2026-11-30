package service

// 迁入订阅（旧系统带过来、没有本站付费订单）换套餐的估算折算：
//
//	实付   旧系统留档（legacy_orders，迁入工具导入的 Xboard 订单）里这位用户最近一笔已完成的新购、续费或升级单的总额，
//	       当作本期付的钱，本期整段当付费时长，再走与付费订阅同一套「剩余时间与剩余流量取少」的比例；
//	       比例不超过 1，所以抵扣最多折到当初实付（用户 2026-11-30 定，待拍板第 64 项：生产上一份到期日在 100 年后的
//	       迁入订阅按下面的估法估出 470.84）。总额是渠道实收，不含旧系统的余额抵扣与手续费（与仪表盘「实付」同口径，偏少）。
//	估算   留档里找不到实付的：按原套餐「现在在售」各档里每天最便宜的那一档，估出本期整段的价钱
//	       （本期总时长 × 最低日价），比例同上（用户 2026-11-23 定）。没有实付记录的怎么估还没定（C1a 回报里问），先保持原样。
//	上限   两种的抵扣都最多抵到新价（优惠后）：只抵不退，不会像 11-11 那样退进现金余额（11-16 一笔 398.84）
//
// 只用在换套餐（报价、建单、后台开单预览）。分销销毁退款、礼品卡换掉走 valuer / reseller，不估算：那两处是退钱，
// 迁入订阅仍按 0。迁入后换过套餐、过期续回的订阅本周期已有本站订单，按真实付费算，不走这里。
// Xboard 每个账号只有一份订阅，迁入工具每个用户至多开一份迁入订阅，所以按用户取实付不会被两份同时用。

import (
	"context"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// estimateImportedBasis 给没有付费订单的迁入订阅估出本期价钱：在 prices 的在售档里取每天最便宜的一档，
// Value = 本期总时长 × 该档日价（向下取整到分，只截一次），PaidSpan = 本期总时长。没有可用档或本期没有时长时原样返回。
func estimateImportedBasis(b prorationBasis, prices []catalogsvc.Price) prorationBasis {
	span := b.PeriodEnd.Sub(b.PeriodStart)
	if span <= 0 {
		return b
	}
	var bestCents *big.Int
	var bestTier time.Duration
	for _, p := range prices {
		if p.Status != catalogsvc.PriceActive || !p.UnitAmount.IsPositive() {
			continue
		}
		tier := subsvc.AddInterval(b.PeriodStart, p.BillingInterval, p.IntervalCount).Sub(b.PeriodStart)
		if tier <= 0 {
			continue
		}
		cents := p.UnitAmount.Shift(money.Scale).BigInt()
		// cents/tier < bestCents/bestTier ⇔ cents×bestTier < bestCents×tier（交叉相乘，不经浮点）
		if bestCents != nil {
			l := new(big.Int).Mul(cents, big.NewInt(int64(bestTier)))
			r := new(big.Int).Mul(bestCents, big.NewInt(int64(tier)))
			if l.Cmp(r) >= 0 {
				continue
			}
		}
		bestCents, bestTier = cents, tier
	}
	if bestCents == nil {
		return b
	}
	value := new(big.Int).Mul(bestCents, big.NewInt(int64(span)))
	value.Quo(value, big.NewInt(int64(bestTier)))
	b.Value = decimal.NewFromBigInt(value, -money.Scale)
	b.PaidSpan = span
	b.Estimated = true
	return b
}

// legacyPaidBasis 给迁入订阅按旧系统实付定本期价钱：Value = paid，PaidSpan = 本期总时长。本期没有时长时原样返回。
func legacyPaidBasis(b prorationBasis, paid decimal.Decimal) prorationBasis {
	span := b.PeriodEnd.Sub(b.PeriodStart)
	if span <= 0 || !paid.IsPositive() {
		return b
	}
	b.Value = paid
	b.PaidSpan = span
	b.Estimated = true
	b.LegacyPaid = true
	return b
}

// legacyPaidKinds 是算迁入订阅实付的旧订单种类：升级单也是这一份当前套餐付的钱（旧系统升级后把之前的单记成「已折抵」）。
var legacyPaidKinds = []string{"new", "renewal", "upgrade"}

// estimateImported 把 bases 里「订阅套餐、本周期没有付费订单、迁入」的几份换成估算基数：留档里有实付的按实付，没有的按在售价估。
func (s *Service) estimateImported(ctx context.Context, srcs []basisSource, bases map[uuid.UUID]prorationBasis) error {
	var ids []uuid.UUID
	for _, src := range srcs {
		b := bases[src.Sub.ID]
		if src.Kind == catalogsvc.KindSubscription && !b.OneTime && !b.Value.IsPositive() {
			ids = append(ids, src.Sub.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	imported, err := s.subs.ImportedSubscriptions(ctx, ids)
	if err != nil {
		return err
	}
	var users []uuid.UUID
	for _, src := range srcs {
		if imported[src.Sub.ID] {
			users = append(users, src.Sub.UserID)
		}
	}
	paid, err := s.legacyLastPaid(ctx, users, legacyPaidKinds)
	if err != nil {
		return err
	}
	prices := map[uuid.UUID][]catalogsvc.Price{}
	for _, src := range srcs {
		if !imported[src.Sub.ID] {
			continue
		}
		if amount, ok := paid[src.Sub.UserID]; ok {
			bases[src.Sub.ID] = legacyPaidBasis(bases[src.Sub.ID], amount)
			continue
		}
		ps, ok := prices[src.Sub.PlanID]
		if !ok {
			detail, err := s.catalog.GetPlan(ctx, src.Sub.PlanID)
			if err != nil {
				return err
			}
			ps = detail.Prices
			prices[src.Sub.PlanID] = ps
		}
		bases[src.Sub.ID] = estimateImportedBasis(bases[src.Sub.ID], ps)
	}
	return nil
}

// loadChangeBases 是换套餐用的 loadBases：迁入订阅在其上加估算。
func (s *Service) loadChangeBases(ctx context.Context, srcs []basisSource) (map[uuid.UUID]prorationBasis, error) {
	bases, err := s.loadBases(ctx, srcs)
	if err != nil {
		return nil, err
	}
	if err := s.estimateImported(ctx, srcs, bases); err != nil {
		return nil, err
	}
	return bases, nil
}

// loadChangeBasis 是换套餐用的 loadBasis（单份）。
func (s *Service) loadChangeBasis(ctx context.Context, sub subsvc.Subscription) (prorationBasis, error) {
	return s.loadBasisOpt(ctx, sub, true)
}

// estimatedExtendDays 把估算抵扣超出新价的部分折成延长天数：excess × 新价格档整天数 ÷ 新价（档价，优惠前），
// 向下取整，最多一整档。新套餐不是订阅套餐（一次性价按天数计，没有档）或新价为 0 时不折，返回 0。
func estimatedExtendDays(excess, unit decimal.Decimal, interval string, count int, now time.Time) int {
	if interval == "" || interval == "one_time" || count <= 0 {
		return 0
	}
	tier := int(subsvc.AddInterval(now, interval, count).Sub(now) / day)
	if tier <= 0 || !unit.IsPositive() || !excess.IsPositive() {
		return 0
	}
	days := excess.Mul(decimal.NewFromInt(int64(tier))).Div(unit).Floor()
	return int(decimal.Min(days, decimal.NewFromInt(int64(tier))).IntPart())
}

// capEstimatedCredit 估算出来的抵扣最多抵到新价（优惠后），多出的不退：返回封顶后的抵扣。
func capEstimatedCredit(b prorationBasis, credit, subtotal, discount decimal.Decimal) decimal.Decimal {
	if !b.Estimated {
		return credit
	}
	return decimal.Min(credit, decimal.Max(subtotal.Sub(discount), decimal.Zero))
}

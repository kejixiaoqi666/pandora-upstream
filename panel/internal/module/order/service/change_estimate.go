package service

// 迁入订阅（旧系统带过来、没有本站付费订单）换套餐的估算折算：
//
//	实付   旧系统留档（legacy_orders，迁入工具导入的 Xboard 订单）里这位用户最近一笔已完成的新购、续费或升级单的
//	       总额 + 余额抵扣（渠道实收加旧系统余额付的部分，不含手续费；全额用余额付的单也算），当作本期付的钱，本期整段当付费时长，再走与付费订阅同一套「剩余时间与剩余流量取少」的比例；
//	       比例不超过 1，所以抵扣最多折到当初实付（用户 2026-11-30 定，待拍板第 64 项：到期日在 100 年后的迁入订阅
//	       按旧的「本期总时长 × 日价」估出的钱远超当初实付，一例几百元）。最近一笔实付为 0（全免券、赠送、手工 0 元）就按 0，
//	       抵扣为 0，不跳过它去找更早的单、也不落到一期价（PR #73 补审 B1）；最近一笔是升级单的，旧系统把之前的单折抵进了它，
//	       按 max(它自己的实付, min(自己的实付 + 顺着折抵追到的旧单实付, 原套餐在升级单那一档的在售价 − 它的优惠)) 算
//	       （offsetClaimed、legacyPaid.cap / value，待拍板第 92、95 项）。
//	一期价 留档里一笔这几种已完成的单都没有的：把原套餐「现在在售」的一期价当作实付（与这一份价格快照同周期的那一档，没有同周期的取在售里
//	       一期价最低的一档），同样本期整段当付费时长、同一个比例，抵扣最多折到这一期价（用户 2026-11-30 定）。
//	上限   两种的抵扣都最多抵到新价（优惠后）：只抵不退，不会像 11-11 那样退进现金余额（11-16 查出过一笔几百元的）
//
// 只用在换套餐（报价、建单、后台开单预览）。分销销毁退款、礼品卡换掉走 valuer / reseller，不估算：那两处是退钱，
// 迁入订阅仍按 0。迁入后换过套餐、过期续回的订阅本周期已有本站订单，按真实付费算，不走这里。
// 留档按用户记、不分订阅：名下有两份以上迁入订阅的用户不用实付，每份都按一期价兜底（singleImportUsers）。

import (
	"bytes"
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// tierPrice 是 prices 里 (interval, count) 那一档的在售正价（同档在售只有一个，库里唯一索引 prices_one_active_offer 保证）。
func tierPrice(prices []catalogsvc.Price, interval string, count int) (decimal.Decimal, bool) {
	for _, p := range prices {
		if p.Status == catalogsvc.PriceActive && p.UnitAmount.IsPositive() && p.BillingInterval == interval && p.IntervalCount == count {
			return p.UnitAmount, true
		}
	}
	return decimal.Zero, false
}

// onePeriodPrice 是迁入订阅没有实付记录时当作实付的一期价：与价格快照同档（interval、interval_count）的在售价；
// 没有同档的取在售里一期价最低的一档（宁少抵，不多抵）。没有正价的在售档时 ok 为 false。
func onePeriodPrice(prices []catalogsvc.Price, interval string, count int) (decimal.Decimal, bool) {
	if p, ok := tierPrice(prices, interval, count); ok {
		return p, true
	}
	return cheapestPrice(prices)
}

// cheapestPrice 是在售各档里最便宜的整档正价（不按月折算）；没有在售正价时 ok 为 false。
func cheapestPrice(prices []catalogsvc.Price) (decimal.Decimal, bool) {
	var cheapest decimal.Decimal
	found := false
	for _, p := range prices {
		if p.Status == catalogsvc.PriceActive && p.UnitAmount.IsPositive() && (!found || p.UnitAmount.LessThan(cheapest)) {
			cheapest, found = p.UnitAmount, true
		}
	}
	return cheapest, found
}

// tierMonths 是价格档的月数：month/n 为 n，year/n 为 12n；别的档（one_time）没有月数。
func tierMonths(interval string, count int) (int64, bool) {
	switch interval {
	case catalogsvc.IntervalMonth:
		return int64(count), count > 0
	case catalogsvc.IntervalYear:
		return 12 * int64(count), count > 0
	}
	return 0, false
}

// perMonthPrice 按月折算出 months 个月的价钱 num ÷ den 元：在售各档「整档价 ÷ 月数」取最低（交叉相乘比，不先除），
// 乘 months。不截分，留成分数，只在按比例折算抵扣时截一次（PR #89 第五轮补审）。没有带月数的在售正价时 ok 为 false。
func perMonthPrice(prices []catalogsvc.Price, months int64) (num decimal.Decimal, den int64, ok bool) {
	var best catalogsvc.Price
	var bestMonths int64
	for _, p := range prices {
		m, ok := tierMonths(p.BillingInterval, p.IntervalCount)
		if p.Status != catalogsvc.PriceActive || !p.UnitAmount.IsPositive() || !ok {
			continue
		}
		if bestMonths == 0 || p.UnitAmount.Mul(decimal.NewFromInt(bestMonths)).LessThan(best.UnitAmount.Mul(decimal.NewFromInt(m))) {
			best, bestMonths = p, m
		}
	}
	if bestMonths == 0 {
		return decimal.Zero, 1, false
	}
	return best.UnitAmount.Mul(decimal.NewFromInt(months)), bestMonths, true
}

// lastTierPrice 是 prices 里 (interval, count) 那一档最近建的价（按 created_at，同一时刻按 id，uuidv7 大的晚建；不论在不在售，
// 0 元也算：目录与价格表都允许 0 元，最近一次是 0 元就是 0，不跳过它去拿更早的正价，PR #89 第六轮补审阻塞）。
// 从来没有过价时 ok 为 false。
func lastTierPrice(prices []catalogsvc.Price, interval string, count int) (decimal.Decimal, bool) {
	var last catalogsvc.Price
	found := false
	for _, p := range prices {
		if p.BillingInterval != interval || p.IntervalCount != count {
			continue
		}
		if !found || p.CreatedAt.After(last.CreatedAt) || (p.CreatedAt.Equal(last.CreatedAt) && bytes.Compare(p.ID[:], last.ID[:]) > 0) {
			last, found = p, true
		}
	}
	return last.UnitAmount, found
}

// legacyPeriodTiers 把旧系统订单的 period 换成本站的价格档（迁移 00098 的取值；onetime、reset_traffic 没有对应档）。
var legacyPeriodTiers = map[string]struct {
	interval string
	count    int
}{
	"monthly":      {catalogsvc.IntervalMonth, 1},
	"quarterly":    {catalogsvc.IntervalMonth, 3},
	"half_yearly":  {catalogsvc.IntervalMonth, 6},
	"yearly":       {catalogsvc.IntervalYear, 1},
	"two_yearly":   {catalogsvc.IntervalYear, 2},
	"three_yearly": {catalogsvc.IntervalYear, 3},
}

// importedPaidBasis 给迁入订阅定本期价钱：Value ÷ ValueDiv = paid ÷ div（旧系统实付，或没有实付记录时的一期价；只有按月
// 折算的上限 div 大于 1），PaidSpan = 本期总时长，
// 之后照付费订阅同一个比例折算，所以抵扣不超过 paid。legacy 标明 paid 取自旧系统留档。本期没有时长或 paid 不为正时不估：
// 基数原样（抵扣为 0，建单不标 credit_estimated）；旧系统留档实付为 0 的只标上 LegacyPaid，确认页据此说明为什么没有抵扣。
func importedPaidBasis(b prorationBasis, paid decimal.Decimal, div int64, legacy bool) prorationBasis {
	if !paid.IsPositive() {
		b.LegacyPaid = legacy
		return b
	}
	span := b.PeriodEnd.Sub(b.PeriodStart)
	if span <= 0 {
		return b
	}
	b.Value = paid
	b.ValueDiv = div
	b.PaidSpan = span
	b.Estimated = true
	b.LegacyPaid = legacy
	return b
}

// legacyPaidKinds 是算迁入订阅实付的旧订单种类：升级单也是这一份当前套餐付的钱（旧系统升级后把之前的单记成「已折抵」）。
var legacyPaidKinds = []string{"new", "renewal", "upgrade"}

// legacyPaid 是一位用户留档里最近一笔已完成的新购、续费或升级单的实付（总额 + 余额抵扣，两列在这里用 decimal 加）：
// Own 是这一单自己的实付；Claimed 只有升级单有，是它顺着折抵（offset）认领到的旧单实付合计（offsetClaimed）；
// Period 与 Discount 是这一单的时长档与优惠，给 cap 定上限。
type legacyPaid struct {
	Own, Claimed decimal.Decimal
	Period       string
	Discount     decimal.Decimal
}

// cap 是估算的升级这一期用户投进去的钱 num ÷ den 元，追到的折抵单以它为上限（待拍板第 95 项，PR #89 第三轮补审应改 1）。
// 这是估值：留档里没有旧系统实际抵进去多少。Xboard buyByPeriod 把升级单的到期日重置成「现在 + 这张单的时长」，所以按「套餐在
// 升级单那一档的价钱 − 这张单的优惠」估。价钱取原套餐现在那一档的在售价；那一档不在售时取 min(按月折算出那一档的价钱
// （perMonthPrice）, 同一档最近一次的价（lastTierPrice，下架的，0 元也算；从来没有过价就只按月折算）)：只用在售价，与「上限用现价」
// 同口径；不看订阅快照那档、也不取最便宜的整档（只剩更长更贵的档时会多抵），长档原价比按月折算便宜时取原价（只剩短档时按月
// 折算会多抵）；都是宁少抵（第 95 项补定，PR #89 第四、五轮补审）。period 没有对应档（onetime、reset_traffic）时取在售各档里
// 最便宜的整档价。同样减优惠，不低于 0。按月折算的不是整分，留成分数（den 是月数，其余为 1），只在按比例折算抵扣时截一次分。
// 都没有正价时 ok 为假。
func (p legacyPaid) cap(prices []catalogsvc.Price) (num decimal.Decimal, den int64, ok bool) {
	den = 1
	if t, known := legacyPeriodTiers[p.Period]; known {
		if num, ok = tierPrice(prices, t.interval, t.count); !ok {
			months, _ := tierMonths(t.interval, t.count)
			if num, den, ok = perMonthPrice(prices, months); ok {
				if last, had := lastTierPrice(prices, t.interval, t.count); had && last.Mul(decimal.NewFromInt(den)).LessThan(num) {
					num, den = last, 1
				}
			}
		}
	} else {
		num, ok = cheapestPrice(prices)
	}
	return decimal.Max(num.Sub(p.Discount.Mul(decimal.NewFromInt(den))), decimal.Zero), den, ok
}

// value 是这一期当作实付的钱（估值）与它是不是追出来的（待拍板第 95 项，12-01 定）：max(Own, min(Own + Claimed, 上限))。
// 旧系统换套餐时把用户全部已完成的单记成已折抵，只把「合计 × 剩余比例」抵进新单、多出的退回旧余额（Xboard
// OrderService::getSurplusValue / open，PR #89 补审阻塞 1），留档里没有抵进去多少，追到的全额里含用掉的与退走的钱，
// 所以以 cap 为上限；升级单自己付的钱不因上限少算。上限是 limit ÷ den 元，结果也是 v ÷ vden 元（取到上限时 vden = den，
// 否则为 1），交叉相乘比较、不先除。没有可用的上限（hasCap 为假）时不用追到的，只按 Own。
func (p legacyPaid) value(limit decimal.Decimal, den int64, hasCap bool) (v decimal.Decimal, vden int64, chain bool) {
	if !p.Claimed.IsPositive() || !hasCap {
		return p.Own, 1, false
	}
	v, vden = limit, den
	if total := p.Own.Add(p.Claimed); total.Mul(decimal.NewFromInt(den)).LessThan(limit) {
		v, vden = total, 1
	}
	if !v.GreaterThan(p.Own.Mul(decimal.NewFromInt(vden))) {
		return p.Own, 1, false
	}
	return v, vden, true
}

// legacyPaidByUser 取 users 各自留档里最近一笔已完成的新购、续费或升级单的实付。
// 不按金额过滤：最近一笔实付为 0（如全免券续的一期）照样是这个人的记录，值为 0；只有留档里一笔也没有的才不在结果里，
// 由调用方按一期价兜底。不能先滤掉 0 元单，否则会落到一期价、或错拿更早的一笔正价单（PR #73 补审 B1）。
// 最近一笔是升级单的（不论自己付没付钱）：旧系统把之前的单折抵进了这一单，顺着折抵认领被折抵的旧单（offsetClaimed，
// 待拍板第 92 项；付过钱的也追是协调线程 12-01 定），上限由调用方按升级单那一档的价钱减优惠定（legacyPaid.cap / value）。
func (s *Service) legacyPaidByUser(ctx context.Context, users []uuid.UUID) (map[uuid.UUID]legacyPaid, error) {
	rows, err := s.repo.LegacyLastPaidByUser(ctx, users, legacyPaidKinds, false)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]legacyPaid, len(rows))
	latest := map[uuid.UUID]repo.LegacyLastPaidRow{}
	var trace []uuid.UUID
	for _, r := range rows {
		out[r.UserID] = legacyPaid{Own: legacyRowPaid(r), Period: r.Period, Discount: r.Discount}
		if r.Kind == legacyUpgrade {
			latest[r.UserID] = r
			trace = append(trace, r.UserID)
		}
	}
	if len(trace) == 0 {
		return out, nil
	}
	chains, err := s.repo.LegacyOffsetChains(ctx, trace, legacyPaidKinds)
	if err != nil {
		return nil, err
	}
	byUser := map[uuid.UUID][]repo.LegacyLastPaidRow{}
	for _, r := range chains {
		byUser[r.UserID] = append(byUser[r.UserID], r)
	}
	for _, u := range trace {
		p := out[u]
		p.Claimed = offsetClaimed(byUser[u], latest[u])
		out[u] = p
	}
	return out, nil
}

const (
	legacyUpgrade = "upgrade"
	legacyOffset  = "offset"
)

func legacyRowPaid(r repo.LegacyLastPaidRow) decimal.Decimal { return r.Total.Add(r.Balance) }

// offsetClaimed 算升级单 target 顺着折抵认领到的旧单实付合计（待拍板第 92 项，12-01 定）。rows 是这个用户已完成与已折抵
// （offset）的新购、续费、升级单，按 created_at、旧系统订单号从早到晚。
//
// 旧系统升级时把用户之前已完成的单记成「已折抵」、按它们的剩余价值抵新单的价钱，升级单只记补的差价（抵到 0 就是 0 元升级单）；
// 全免券、赠送、手工改成 0 元的升级单前面没有可认领的折抵单，结果为 0。留档里没有升级单与被折抵单之间的关联字段，只能按时间认：
// 从早到晚逐行走，折抵单进池子，每张升级单把池子全部收走（它前面、上一张升级单之后的折抵单）。被收走的升级单自己也被折抵时
// （链式），它的值（自己的实付 + 它认领的，不设上限；上限只在最后由 legacyPaid.value 定）放回池子交给下一张。每张旧单的实付
// 最多被计一次。
//
// 时间只到秒（Xboard 存 Unix 秒），同一秒里的先后靠旧系统订单号排：Xboard 订单号自增，升级单折抵哪些单在它建单时就定了，
// 又不许同时挂两张未付单，所以按 (created_at, 订单号) 严格逐行走就对，同一秒里没有拿不准的情况（PR #89 第三轮补审应改 2）。
func offsetClaimed(rows []repo.LegacyLastPaidRow, target repo.LegacyLastPaidRow) decimal.Decimal {
	pool := decimal.Zero // 还没被认领的折抵单的值
	for _, r := range rows {
		switch {
		case r.SourceOrderID == target.SourceOrderID:
			return pool
		case r.Kind == legacyUpgrade:
			claimed := pool
			pool = decimal.Zero
			if r.Status == legacyOffset {
				pool = legacyRowPaid(r).Add(claimed)
			}
		case r.Status == legacyOffset:
			pool = pool.Add(legacyRowPaid(r))
		}
	}
	return decimal.Zero
}

// estimateImported 把 bases 里「订阅套餐、本周期没有付费订单、迁入」的几份换成估算基数：留档里有记录的按实付（实付为 0 的
// 基数不变，抵扣为 0），一笔记录也没有的按一期在售价。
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
	seen := map[uuid.UUID]bool{}
	for _, src := range srcs {
		if imported[src.Sub.ID] && !seen[src.Sub.UserID] {
			seen[src.Sub.UserID] = true
			users = append(users, src.Sub.UserID)
		}
	}
	single, err := s.singleImportUsers(ctx, users)
	if err != nil {
		return err
	}
	paid, err := s.legacyPaidByUser(ctx, single)
	if err != nil {
		return err
	}
	prices := map[uuid.UUID][]catalogsvc.Price{}
	// planPrices 是 src 原套餐现在的价格档（按套餐读一次）：没有记录时取一期价当作实付，追出来的实付按它定上限
	planPrices := func(src basisSource) ([]catalogsvc.Price, error) {
		ps, ok := prices[src.Sub.PlanID]
		if !ok {
			detail, err := s.catalog.GetPlan(ctx, src.Sub.PlanID)
			if err != nil {
				return nil, err
			}
			ps = detail.Prices
			prices[src.Sub.PlanID] = ps
		}
		return ps, nil
	}
	for _, src := range srcs {
		if !imported[src.Sub.ID] {
			continue
		}
		p, recorded := paid[src.Sub.UserID]
		if recorded && !p.Claimed.IsPositive() {
			bases[src.Sub.ID] = importedPaidBasis(bases[src.Sub.ID], p.Own, 1, true)
			continue
		}
		ps, err := planPrices(src)
		if err != nil {
			return err
		}
		if recorded {
			v, div, chain := p.value(p.cap(ps))
			b := importedPaidBasis(bases[src.Sub.ID], v, div, true)
			b.LegacyChain = chain
			bases[src.Sub.ID] = b
			continue
		}
		if price, ok := onePeriodPrice(ps, src.Sub.Price.Interval, src.Sub.Price.IntervalCount); ok {
			bases[src.Sub.ID] = importedPaidBasis(bases[src.Sub.ID], price, 1, false)
		}
	}
	return nil
}

// singleImportUsers 从 users 里挑出名下只有一份迁入订阅（续费窗口没关的）的用户。旧系统留档按用户记、不分订阅，
// 名下有两份以上迁入订阅时同一笔实付会被每份各抵一次（PR #73 补审 S4），这种用户谁也不用实付，每份都按一期价兜底。
// 报价与后台开单预览每次只看一个用户，按用户读一次订阅列表。
func (s *Service) singleImportUsers(ctx context.Context, users []uuid.UUID) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, u := range users {
		all, err := s.subs.ByUser(ctx, u)
		if err != nil {
			return nil, err
		}
		var ids []uuid.UUID
		for _, sum := range all.Subscriptions {
			if sum.RenewalClosedAt == nil {
				ids = append(ids, sum.ID)
			}
		}
		imported, err := s.subs.ImportedSubscriptions(ctx, ids)
		if err != nil {
			return nil, err
		}
		n := 0
		for _, ok := range imported {
			if ok {
				n++
			}
		}
		if n <= 1 {
			out = append(out, u)
		}
	}
	return out, nil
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

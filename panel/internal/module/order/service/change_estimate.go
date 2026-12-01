package service

// 迁入订阅（旧系统带过来、没有本站付费订单）换套餐的估算折算：
//
//	实付   旧系统留档（legacy_orders，迁入工具导入的 Xboard 订单）里这位用户最近一笔已完成的新购、续费或升级单的
//	       总额 + 余额抵扣（渠道实收加旧系统余额付的部分，不含手续费；全额用余额付的单也算），当作本期付的钱，本期整段当付费时长，再走与付费订阅同一套「剩余时间与剩余流量取少」的比例；
//	       比例不超过 1，所以抵扣最多折到当初实付（用户 2026-11-30 定，待拍板第 64 项：到期日在 100 年后的迁入订阅
//	       按旧的「本期总时长 × 日价」估出的钱远超当初实付，一例几百元）。最近一笔实付为 0（全免券、赠送、手工 0 元）就按 0，
//	       抵扣为 0，不跳过它去找更早的单、也不落到一期价（PR #73 补审 B1）；最近一笔是升级单的，旧系统把之前的单折抵进了它，
//	       按它自己的实付加上顺着折抵追到的旧单实付算（offsetFundedPaid，待拍板第 92 项）。
//	一期价 留档里一笔这几种已完成的单都没有的：把原套餐「现在在售」的一期价当作实付（与这一份价格快照同周期的那一档，没有同周期的取在售里
//	       一期价最低的一档），同样本期整段当付费时长、同一个比例，抵扣最多折到这一期价（用户 2026-11-30 定）。
//	上限   两种的抵扣都最多抵到新价（优惠后）：只抵不退，不会像 11-11 那样退进现金余额（11-16 查出过一笔几百元的）
//
// 只用在换套餐（报价、建单、后台开单预览）。分销销毁退款、礼品卡换掉走 valuer / reseller，不估算：那两处是退钱，
// 迁入订阅仍按 0。迁入后换过套餐、过期续回的订阅本周期已有本站订单，按真实付费算，不走这里。
// 留档按用户记、不分订阅：名下有两份以上迁入订阅的用户不用实付，每份都按一期价兜底（singleImportUsers）。

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// onePeriodPrice 是迁入订阅没有实付记录时当作实付的一期价：prices 里与价格快照同档（interval、interval_count）的在售价
// （同档在售只有一个，库里唯一索引 prices_one_active_offer 保证）；没有同档的取在售里一期价最低的一档（宁少抵，不多抵）。
// 没有正价的在售档时 ok 为 false。
func onePeriodPrice(prices []catalogsvc.Price, interval string, count int) (decimal.Decimal, bool) {
	var cheapest decimal.Decimal
	found := false
	for _, p := range prices {
		if p.Status != catalogsvc.PriceActive || !p.UnitAmount.IsPositive() {
			continue
		}
		if p.BillingInterval == interval && p.IntervalCount == count {
			return p.UnitAmount, true
		}
		if !found || p.UnitAmount.LessThan(cheapest) {
			cheapest, found = p.UnitAmount, true
		}
	}
	return cheapest, found
}

// importedPaidBasis 给迁入订阅定本期价钱：Value = paid（旧系统实付，或没有实付记录时的一期价），PaidSpan = 本期总时长，
// 之后照付费订阅同一个比例折算，所以抵扣不超过 paid。legacy 标明 paid 取自旧系统留档。本期没有时长或 paid 不为正时不估：
// 基数原样（抵扣为 0，建单不标 credit_estimated）；旧系统留档实付为 0 的只标上 LegacyPaid，确认页据此说明为什么没有抵扣。
func importedPaidBasis(b prorationBasis, paid decimal.Decimal, legacy bool) prorationBasis {
	if !paid.IsPositive() {
		b.LegacyPaid = legacy
		return b
	}
	span := b.PeriodEnd.Sub(b.PeriodStart)
	if span <= 0 {
		return b
	}
	b.Value = paid
	b.PaidSpan = span
	b.Estimated = true
	b.LegacyPaid = legacy
	return b
}

// legacyPaidKinds 是算迁入订阅实付的旧订单种类：升级单也是这一份当前套餐付的钱（旧系统升级后把之前的单记成「已折抵」）。
var legacyPaidKinds = []string{"new", "renewal", "upgrade"}

// legacyPaidByUser 取 users 各自留档里最近一笔已完成的新购、续费或升级单的实付（总额 + 余额抵扣，两列在这里用 decimal 加）。
// 不按金额过滤：最近一笔实付为 0（如全免券续的一期）照样是这个人的记录，值为 0；只有留档里一笔也没有的才不在结果里，
// 由调用方按一期价兜底。不能先滤掉 0 元单，否则会落到一期价、或错拿更早的一笔正价单（PR #73 补审 B1）。
// 最近一笔是升级单的（不论自己付没付钱）：旧系统把之前的单折抵进了这一单，顺着折抵追到被折抵的旧单，按它自己的实付加上
// 它们的实付算（offsetFundedPaid，待拍板第 92 项；付过钱的也追是协调线程 12-01 定）。
func (s *Service) legacyPaidByUser(ctx context.Context, users []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	rows, err := s.repo.LegacyLastPaidByUser(ctx, users, legacyPaidKinds, false)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]decimal.Decimal, len(rows))
	latest := map[uuid.UUID]repo.LegacyLastPaidRow{}
	var trace []uuid.UUID
	for _, r := range rows {
		paid := legacyRowPaid(r)
		out[r.UserID] = paid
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
		out[u] = offsetFundedPaid(byUser[u], latest[u])
	}
	return out, nil
}

const (
	legacyUpgrade = "upgrade"
	legacyOffset  = "offset"
)

func legacyRowPaid(r repo.LegacyLastPaidRow) decimal.Decimal { return r.Total.Add(r.Balance) }

// offsetFundedPaid 算升级单 target 这一期用户实际投进去的钱（待拍板第 92 项，12-01 定）：它自己的实付，加上它认领的折抵单的实付。
// rows 是这个用户已完成与已折抵（offset）的新购、续费、升级单，按 created_at、旧系统订单号从早到晚。
//
// 旧系统升级时把用户之前已完成的单记成「已折抵」、按它们的剩余价值抵新单的价钱，升级单只记补的差价（抵到 0 就是 0 元升级单）。
// 只看升级单自己付的那部分会少抵，所以付没付钱都往下追（付过钱的也追是协调线程 12-01 定，理由同第 92 项：按这一期实际投进去的
// 钱算）；全免券、赠送、手工改成 0 元的升级单前面没有可认领的折抵单，结果为 0。
// 留档里没有升级单与被折抵单之间的关联字段，只能按时间认：一张升级单认领「created_at 不晚于它（同一时刻也算）、在上一张认领过的
// 升级单之后」还没被认领的折抵单，也就是从早到晚走一遍、每张升级单把手里攒着的折抵单全部收走。被收走的升级单自己也被折抵时
// （链式），它按同样的办法算出的值（自己的实付 + 它认领的）再交给下一张。
// 时间只到秒（Xboard 存 Unix 秒），同一秒里的先后只能靠订单号排，是已知限制。拿不准的只有同一时刻有几张升级单：这一刻的折抵单
// 都交给 target（target 不在这一刻时交给订单号最大、最靠后的那张），越靠后越可能一路传到 target，对用户有利。
// 每张旧单的实付最多被计一次，结果不超过 target 与被认领旧单实付的合计。
func offsetFundedPaid(rows []repo.LegacyLastPaidRow, target repo.LegacyLastPaidRow) decimal.Decimal {
	var pool []decimal.Decimal // 还没被认领的折抵单各自的值
	for i := 0; i < len(rows) && !rows[i].CreatedAt.After(target.CreatedAt); {
		j := i
		for j < len(rows) && rows[j].CreatedAt.Equal(rows[i].CreatedAt) {
			j++
		}
		group := rows[i:j]
		i = j
		claimer := -1
		for k, r := range group {
			if r.Kind != legacyUpgrade {
				continue
			}
			claimer = k
			if r.SourceOrderID == target.SourceOrderID {
				break
			}
		}
		for k, r := range group {
			if k != claimer && r.Status == legacyOffset {
				pool = append(pool, legacyRowPaid(r))
			}
		}
		if claimer < 0 {
			continue
		}
		c := group[claimer]
		v := legacyRowPaid(c)
		for _, p := range pool {
			v = v.Add(p)
		}
		pool = pool[:0]
		if c.SourceOrderID == target.SourceOrderID {
			return v
		}
		if c.Status == legacyOffset {
			pool = append(pool, v)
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
	for _, src := range srcs {
		if !imported[src.Sub.ID] {
			continue
		}
		if amount, ok := paid[src.Sub.UserID]; ok {
			bases[src.Sub.ID] = importedPaidBasis(bases[src.Sub.ID], amount, true)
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
		if price, ok := onePeriodPrice(ps, src.Sub.Price.Interval, src.Sub.Price.IntervalCount); ok {
			bases[src.Sub.ID] = importedPaidBasis(bases[src.Sub.ID], price, false)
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

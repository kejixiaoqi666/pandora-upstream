package service

import (
	"context"
	"maps"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// salesTopPlans 是按套餐拆分最多单列几个，其余并进「其它」。
const salesTopPlans = 6

// expiringHorizons 是到期前瞻的几档天数（累计：7 天内包含 3 天内）。
var expiringHorizons = []int{3, 7, 30}

// KindSales 是一种订单类型的销售额。
type KindSales struct {
	Kind   string
	Amount decimal.Decimal
	Orders int64
}

// PlanSales 是一个套餐的销售额；PlanID 为零值的一行是「其它」（排在前面之外的套餐合并）。
type PlanSales struct {
	PlanID uuid.UUID
	Name   string
	Amount decimal.Decimal
	Orders int64
}

// ExpiringBucket 是 N 天内到期的生效订阅：数量，以及按各自上一笔新购或续费实付估的续费额。
type ExpiringBucket struct {
	WithinDays int
	Count      int64
	// Estimate 只算有付费记录的订阅（试用、人工送的没有）；NoHistory 是没有付费记录、没法估的数量
	Estimate  decimal.Decimal
	NoHistory int64
}

// SalesInsight 给看板的销售拆分与到期前瞻。
type SalesInsight struct {
	Days     int
	Kinds    []KindSales
	Plans    []PlanSales
	Expiring []ExpiringBucket
}

// SalesInsight 汇总近 days 天（站点时区，含今天）套餐销售的类型与套餐拆分，以及未来 30 天内的到期前瞻。
func (s *Service) SalesInsight(ctx context.Context, days int) (SalesInsight, error) {
	if days == 0 {
		days = 30
	}
	if days != 7 && days != 30 && days != 90 {
		return SalesInsight{}, errs.Invalid(map[string]string{"days": "只支持 7、30、90"})
	}
	return cached(ctx, s, "report:v1:sales:"+strconv.Itoa(days), func(ctx context.Context) (SalesInsight, error) {
		return s.loadSalesInsight(ctx, days)
	})
}

func (s *Service) loadSalesInsight(ctx context.Context, days int) (SalesInsight, error) {
	loc, err := s.location(ctx)
	if err != nil {
		return SalesInsight{}, err
	}
	now := s.now()
	from := addDays(midnight(now, loc), -(days - 1))
	sales, err := s.deps.Orders.SalesBreakdown(ctx, from, now.Add(time.Second))
	if err != nil {
		return SalesInsight{}, err
	}
	out := SalesInsight{Days: days, Kinds: []KindSales{}, Plans: []PlanSales{}}
	for _, k := range sales.Kinds {
		out.Kinds = append(out.Kinds, KindSales{Kind: k.Kind, Amount: k.Amount, Orders: k.Orders})
	}
	other := PlanSales{Amount: decimal.Zero}
	for i, p := range sales.Plans {
		if i < salesTopPlans {
			out.Plans = append(out.Plans, PlanSales{PlanID: p.PlanID, Name: p.Name, Amount: p.Amount, Orders: p.Orders})
			continue
		}
		other.Amount = other.Amount.Add(p.Amount)
		other.Orders += p.Orders
	}
	if other.Orders > 0 {
		other.Name = "其它套餐"
		out.Plans = append(out.Plans, other)
	}

	horizon := expiringHorizons[len(expiringHorizons)-1]
	expiring, err := s.deps.Subscriptions.ExpiringLive(ctx, now, now.AddDate(0, 0, horizon))
	if err != nil {
		return SalesInsight{}, err
	}
	ids := make([]uuid.UUID, len(expiring))
	for i, e := range expiring {
		ids[i] = e.ID
	}
	paid, err := byChunks(ctx, ids, s.deps.Orders.LastPaidAmounts)
	if err != nil {
		return SalesInsight{}, err
	}
	// 面板里没有付费订单的订阅（多半是迁入的），按所有者在旧系统最近一笔新购或续费估
	var missing []uuid.UUID
	for _, id := range ids {
		if _, ok := paid[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		owners, err := byChunks(ctx, missing, s.deps.Subscriptions.OwnersBySubscription)
		if err != nil {
			return SalesInsight{}, err
		}
		// 一个用户可能有几份订阅同时到期，去重后再查
		seen := make(map[uuid.UUID]struct{}, len(owners))
		ownerIDs := make([]uuid.UUID, 0, len(owners))
		for _, u := range owners {
			if _, ok := seen[u]; !ok {
				seen[u] = struct{}{}
				ownerIDs = append(ownerIDs, u)
			}
		}
		legacy, err := byChunks(ctx, ownerIDs, s.deps.Orders.LegacyLastPaidByUser)
		if err != nil {
			return SalesInsight{}, err
		}
		for sub, u := range owners {
			if amount, ok := legacy[u]; ok {
				paid[sub] = amount
			}
		}
	}
	out.Expiring = make([]ExpiringBucket, len(expiringHorizons))
	for i, d := range expiringHorizons {
		out.Expiring[i] = ExpiringBucket{WithinDays: d, Estimate: decimal.Zero}
	}
	for _, e := range expiring {
		amount, has := paid[e.ID]
		for i, d := range expiringHorizons {
			if e.PeriodEnd.After(now.AddDate(0, 0, d)) {
				continue
			}
			b := &out.Expiring[i]
			b.Count++
			if has {
				b.Estimate = b.Estimate.Add(amount)
			} else {
				b.NoHistory++
			}
		}
	}
	return out, nil
}

// byChunks 把 ids 每 ownerChunk 个一批交给 fetch（属主的批量读，一批一条 IN 查询），合并结果。
// 到期前瞻的订阅数随在用订阅数增长、没有上限；GORM 把 IN ? 展开成逐个参数，一次全交过去超过 PG 单条语句 65535 个参数会直接报错。
func byChunks[V any](ctx context.Context, ids []uuid.UUID, fetch func(context.Context, []uuid.UUID) (map[uuid.UUID]V, error)) (map[uuid.UUID]V, error) {
	out := make(map[uuid.UUID]V, len(ids))
	for start := 0; start < len(ids); start += ownerChunk {
		got, err := fetch(ctx, ids[start:min(start+ownerChunk, len(ids))])
		if err != nil {
			return nil, err
		}
		maps.Copy(out, got)
	}
	return out, nil
}

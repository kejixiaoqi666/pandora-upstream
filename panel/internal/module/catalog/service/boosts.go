package service

// 流量加油包挂在订阅套餐上（表 plan_boosts，属主 catalog）：每档一个流量大小和价格，整体替换式改。
// 订单行快照了流量与金额，所以档位可以随时改、不随版本冻结；买到的流量本期结束作废（见 module-order）。

import (
	"context"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
)

const (
	// maxBoostTiers 是一个套餐最多配几档加油包。
	maxBoostTiers = 6
	// minBoostBytes、maxBoostBytes 是单档流量的范围：1 GiB 到 10 TiB（与后台「加流量」同上界）。
	minBoostBytes = int64(1) << 30
	maxBoostBytes = int64(10) << 40
)

// validateBoosts 校验档位：只有订阅套餐能配；至多 maxBoostTiers 档；流量在范围内且不重复；价格是大于 0 的合法金额。
func validateBoosts(kind string, boosts []Boost, fields map[string]string) {
	if len(boosts) == 0 {
		return
	}
	if kind != KindSubscription {
		fields["boosts"] = "只有订阅套餐能设流量加油包"
		return
	}
	if len(boosts) > maxBoostTiers {
		fields["boosts"] = fmt.Sprintf("最多 %d 档", maxBoostTiers)
		return
	}
	seen := map[int64]bool{}
	for i, b := range boosts {
		key := fmt.Sprintf("boosts.%d", i)
		if b.TrafficBytes < minBoostBytes || b.TrafficBytes > maxBoostBytes {
			fields[key+".traffic_bytes"] = "流量为 1 GiB 到 10 TiB"
		} else if seen[b.TrafficBytes] {
			fields[key+".traffic_bytes"] = "这一档流量重复了"
		}
		seen[b.TrafficBytes] = true
		checkAmount(key+".price", b.Price, true, fields)
	}
}

// boostsTx 在调用方事务里整体替换套餐的加油包档位（空 = 全部关掉），立即生效；输入已校验、套餐已锁，返回推进后的 row_version。
func (s *Service) boostsTx(ctx context.Context, cur model.Plan, expected int64, boosts []Boost) (int64, error) {
	before, err := s.repo.Boosts(ctx, []uuid.UUID{cur.ID})
	if err != nil {
		return 0, err
	}
	rows := make([]model.PlanBoost, len(boosts))
	for i, b := range boosts {
		rows[i] = model.PlanBoost{TrafficBytes: b.TrafficBytes, Price: b.Price, Sort: i}
	}
	if err := s.repo.ReplaceBoosts(ctx, cur.ID, rows); err != nil {
		return 0, err
	}
	next, err := s.bumpPlanRow(ctx, cur.ID, expected)
	if err != nil {
		return 0, err
	}
	return next, s.writeAudit(ctx, ActionPlanBoosts, ResourcePlan, cur.ID, map[string]any{
		"before": map[string]any{"boosts": boostsAudit(before[cur.ID]), "row_version": expected},
		"after":  map[string]any{"boosts": boostsAuditOf(boosts), "row_version": next},
	})
}

// boostsChanged 判断表单里的档位与现有档位是否不同（都按流量从小到大比，现有档位读出来就是这个顺序）。
func boostsChanged(before, next []Boost) bool {
	if len(before) != len(next) {
		return true
	}
	next = append([]Boost(nil), next...)
	sort.Slice(next, func(i, j int) bool { return next[i].TrafficBytes < next[j].TrafficBytes })
	for i := range before {
		if before[i].TrafficBytes != next[i].TrafficBytes || !before[i].Price.Equal(next[i].Price) {
			return true
		}
	}
	return false
}

func boostsAudit(rows []model.PlanBoost) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, b := range rows {
		out = append(out, boostAuditRow(b.TrafficBytes, b.Price))
	}
	return out
}

func boostsAuditOf(bs []Boost) []map[string]any {
	out := make([]map[string]any, 0, len(bs))
	for _, b := range bs {
		out = append(out, boostAuditRow(b.TrafficBytes, b.Price))
	}
	return out
}

func boostAuditRow(bytes int64, price decimal.Decimal) map[string]any {
	return map[string]any{"traffic_bytes": bytes, "price": price.StringFixed(2)}
}

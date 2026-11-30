package repo

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// Boosts 批量取套餐的加油包档位（一条 SQL）：套餐 id → 档位，按流量从小到大。没配的套餐不在 map 里。
func (r *Repo) Boosts(ctx context.Context, planIDs []uuid.UUID) (map[uuid.UUID][]model.PlanBoost, error) {
	out := make(map[uuid.UUID][]model.PlanBoost)
	if len(planIDs) == 0 {
		return out, nil
	}
	var rows []model.PlanBoost
	if err := r.d.Conn(ctx).Where("plan_id IN ?", planIDs).Order("plan_id, traffic_bytes").Find(&rows).Error; err != nil {
		return nil, mapErr(err)
	}
	for _, b := range rows {
		out[b.PlanID] = append(out[b.PlanID], b)
	}
	return out, nil
}

// ReplaceBoosts 整体替换一个套餐的档位（调用方已锁套餐行并校验）。
func (r *Repo) ReplaceBoosts(ctx context.Context, planID uuid.UUID, rows []model.PlanBoost) error {
	if err := r.d.Conn(ctx).Exec("DELETE FROM plan_boosts WHERE plan_id = ?", planID).Error; err != nil {
		return mapErr(err)
	}
	if len(rows) == 0 {
		return nil
	}
	for i := range rows {
		if err := money.Check(rows[i].Price); err != nil {
			return err
		}
		rows[i].PlanID = planID
	}
	return mapErr(r.d.Conn(ctx).Create(&rows).Error)
}

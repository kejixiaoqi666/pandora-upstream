package service

// 套餐手动排序：后台一次提交全部套餐的新顺序，服务整表重写为 10、20、30…。
// 排序号只决定展示顺序：不动 row_version（不让正在编辑某个套餐的人撞上乐观锁），不动版本、价格、订阅。

import (
	"context"
	"slices"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// planOrderStep 是相邻套餐排序号的间隔；新建套餐排在最大号之后再加一个间隔。
const planOrderStep = 10

// ReorderPlans 按 ids 的顺序重写全部套餐的排序号。ids 必须恰好是现有的全部套餐（含已归档）、不重复；
// 对不上（别人刚新建或套餐列表已过期）返回 409，让后台刷新后再排。整批在一个事务里，写一条审计。
func (s *Service) ReorderPlans(ctx context.Context, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return errs.Invalid(map[string]string{"ids": "至少要有一个套餐"})
	}
	seen := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			return errs.Invalid(map[string]string{"ids": "套餐 ID 不能重复"})
		}
		seen[id] = true
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		all, err := s.repo.LockAllPlanIDs(ctx)
		if err != nil {
			return err
		}
		if len(all) != len(ids) {
			return errs.Newf(errs.Conflict, "套餐列表已变化，请刷新后再调整顺序")
		}
		for _, id := range all {
			if !seen[id] {
				return errs.Newf(errs.Conflict, "套餐列表已变化，请刷新后再调整顺序")
			}
		}
		for i, id := range ids {
			if err := s.repo.SetPlanSortOrder(ctx, id, (i+1)*planOrderStep); err != nil {
				return err
			}
			s.catalogChanged(ctx, rtTablePlans, realtime.OpUpdate, id)
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionPlanOrder, ResourceType: ResourcePlanSet,
			Data: map[string]any{"count": len(ids), "order": slices.Clone(ids)}})
	})
	return catalogErr(err)
}

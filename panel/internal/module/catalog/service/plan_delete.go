package service

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

var (
	// ErrPlanInUse 是删除被用过的套餐：订阅、订单、礼品卡、试用、独立节点、优惠券任何一处引用过都不能删。
	ErrPlanInUse = errs.Newf(errs.Conflict, "这个套餐已经被订阅、订单、礼品卡、试用、独立节点或优惠券用过，不能删除；可以在「销售」里停售并隐藏")
	// ErrPlanIsTrial 是删除注册试用套餐。
	ErrPlanIsTrial = errs.Newf(errs.Conflict, "这是注册试用套餐，先在注册设置里换掉再删除")
)

// DeletePlan 物理删除一个从没用过的套餐（连同版本、价格、额度、权限组等子表），不可恢复。
// 是否用过由库函数 purge_plan 按外键逐条核对（以后新加引用套餐的表也自动算进去）；审计里留名称与代码。
func (s *Service) DeletePlan(ctx context.Context, planID uuid.UUID) error {
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.PlanByID(ctx, planID, repo.ForUpdate)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		if err := s.repo.PurgePlan(ctx, planID); err != nil {
			return err
		}
		s.catalogChanged(ctx, rtTablePlans, realtime.OpDelete, planID)
		return s.writeAudit(ctx, ActionPlanDelete, ResourcePlan, planID, map[string]any{
			"before": map[string]any{"code": cur.Code, "name": cur.Name, "kind": cur.Kind, "row_version": cur.RowVersion},
		})
	})
	switch {
	case errors.Is(err, repo.ErrPlanInUse):
		return ErrPlanInUse
	case errors.Is(err, repo.ErrPlanIsTrial):
		return ErrPlanIsTrial
	}
	return catalogErr(err)
}

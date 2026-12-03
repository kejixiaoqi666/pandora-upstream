package service

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

var (
	// ErrPlanIsTrial 是删除注册试用套餐。
	ErrPlanIsTrial = errs.Newf(errs.Conflict, "这是注册试用套餐，先在注册设置里换掉再删除")
	// ErrPlanDeleted 是改一个已删除的套餐（软删后不能再编辑、不能再删）。
	ErrPlanDeleted = errs.Newf(errs.Conflict, "这个套餐已经删除了，不能再改")
)

// 删除方式：没用过的物理删除；用过的软删（留行，老用户跑到到期、不能续费）。
const (
	DeletePurge = "purge"
	DeleteSoft  = "soft"
)

// PlanDeletePreview 是删套餐前给后台看的：会怎么删、删不掉的原因与该去哪改。
type PlanDeletePreview struct {
	// Mode 是 DeletePurge 或 DeleteSoft；Blocked 为真时为空
	Mode string
	// Blocked 为真表示删不掉，Reason 写原因，Fix 是该去哪改（前端据此给直达按钮）
	Blocked bool
	Reason  string
	Fix     string
}

// FixTrialPlan 是「删不掉：先在注册设置里换掉试用套餐」的去处。
const FixTrialPlan = "settings.signup"

// PreviewPlanDelete 删除前预检：在事务里试删一次（同一个 purge_plan，口径与真删完全一样）再撤回，不改任何数据。
func (s *Service) PreviewPlanDelete(ctx context.Context, planID uuid.UUID) (PlanDeletePreview, error) {
	var out PlanDeletePreview
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.PlanByID(ctx, planID, repo.ForUpdate)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		if cur.DeletedAt != nil {
			return ErrPlanDeleted
		}
		switch err := s.repo.PurgePlan(ctx, planID); {
		case err == nil:
			out.Mode = DeletePurge
			return s.repo.RollbackPurge(ctx)
		case errors.Is(err, repo.ErrPlanInUse):
			out.Mode = DeleteSoft
		case errors.Is(err, repo.ErrPlanIsTrial):
			out = PlanDeletePreview{Blocked: true, Reason: ErrPlanIsTrial.Message, Fix: FixTrialPlan}
		default:
			return err
		}
		return nil
	})
	if err != nil {
		return PlanDeletePreview{}, catalogErr(err)
	}
	return out, nil
}

// DeletePlan 删除一个套餐，返回删除方式。从没用过的（purge_plan 按外键逐条核对，以后新加引用套餐的表也自动算进去）
// 物理删除连同版本、价格、额度、权限组等子表；被订阅、订单、礼品卡、试用、独立节点、优惠券或定向公告用过的软删：
// 留行、打上删除时刻与操作人，关掉新购、续费、换入并隐藏，老用户跑到到期、不能续费（用户 11-30 定，待拍板清单第 35 项），
// 订单与账本照常显示原名。注册试用套餐两种都不行。审计里留名称、代码与删除方式。
func (s *Service) DeletePlan(ctx context.Context, planID uuid.UUID) (string, error) {
	var mode string
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.PlanByID(ctx, planID, repo.ForUpdate)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		if cur.DeletedAt != nil {
			return ErrPlanDeleted
		}
		mode = DeletePurge
		switch err := s.repo.PurgePlan(ctx, planID); {
		case err == nil:
			s.catalogChanged(ctx, rtTablePlans, realtime.OpDelete, planID)
		case errors.Is(err, repo.ErrPlanInUse):
			mode = DeleteSoft
			var by *uuid.UUID
			if p, ok := authn.From(ctx); ok {
				by = &p.UserID
			}
			ok, err := s.repo.SoftDeletePlan(ctx, planID, by, s.now())
			if err != nil {
				return err
			}
			if !ok {
				return ErrPlanDeleted
			}
			s.catalogChanged(ctx, rtTablePlans, realtime.OpUpdate, planID)
		case errors.Is(err, repo.ErrPlanIsTrial):
			return ErrPlanIsTrial
		default:
			return err
		}
		return s.writeAudit(ctx, ActionPlanDelete, ResourcePlan, planID, map[string]any{
			"mode":   mode,
			"before": map[string]any{"code": cur.Code, "name": cur.Name, "kind": cur.Kind, "row_version": cur.RowVersion},
		})
	})
	if err != nil {
		return "", catalogErr(err)
	}
	return mode, nil
}

// fillDeletedBy 给已删除的套餐补「谁删的」邮箱（一条 SQL）；账号已删的留空。
func (s *Service) fillDeletedBy(ctx context.Context, plans []Plan) error {
	ids := make([]uuid.UUID, 0)
	for _, p := range plans {
		if p.DeletedBy != nil {
			ids = append(ids, *p.DeletedBy)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	emails, err := s.users.Emails(ctx, ids)
	if err != nil {
		return err
	}
	for i := range plans {
		if plans[i].DeletedBy == nil {
			continue
		}
		if e, ok := emails[*plans[i].DeletedBy]; ok {
			plans[i].DeletedByEmail = &e
		}
	}
	return nil
}

// PlanDeleted 报告套餐此刻是否已删除（软删）；不存在也当已删除。order 结算与发起付款用：删套餐前下的待付单
// 到账后不开通、钱转余额（与节点商品下架同一条路）。共享锁持到调用方提交，与 DeletePlan 的 FOR UPDATE 互斥：
// 结算先到，删套餐等它提交（那时已有订阅引用，软删）；删套餐先到，结算读到已删除。
func (s *Service) PlanDeleted(ctx context.Context, planID uuid.UUID) (bool, error) {
	p, ok, err := s.repo.PlanByID(ctx, planID, repo.ForShare)
	if err != nil {
		return false, catalogErr(err)
	}
	return !ok || p.DeletedAt != nil, nil
}

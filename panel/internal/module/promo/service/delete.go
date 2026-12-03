package service

import (
	"context"
	"errors"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/promo/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ErrCouponDeleted 是改一张已删除的券（软删后不能再启用、不能再删）。
var ErrCouponDeleted = errs.Newf(errs.Conflict, "这张优惠码已经删除了，不能再改")

// 删除方式：没用过的物理删除；用过的软删（留行并停用，订单里照常显示原代码）。
const (
	DeletePurge = "purge"
	DeleteSoft  = "soft"
)

// DeletePreview 是删券前给后台看的：会怎么删，以及被多少条核销记录（每条对应一张下过单的订单）引用、其中仍有效的有几条。
type DeletePreview struct {
	Mode        string
	Redemptions int64
	Active      int64
}

// PreviewDelete 删除前预检：在事务里试删一次（与真删同一条 DELETE，口径一致）再撤回，不改任何数据。
func (s *Service) PreviewDelete(ctx context.Context, id uuid.UUID) (DeletePreview, error) {
	var out DeletePreview
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		c, found, err := s.repo.CouponForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		if c.DeletedAt != nil {
			return ErrCouponDeleted
		}
		refs, err := s.repo.CouponRefCounts(ctx, id)
		if err != nil {
			return err
		}
		out.Redemptions, out.Active = refs.Redemptions, refs.Active
		switch err := s.repo.PurgeCoupon(ctx, id); {
		case err == nil:
			out.Mode = DeletePurge
			return s.repo.RollbackPurge(ctx)
		case errors.Is(err, repo.ErrCouponInUse):
			out.Mode = DeleteSoft
			return nil
		default:
			return err
		}
	})
	if err != nil {
		return DeletePreview{}, err
	}
	return out, nil
}

// DeleteCoupon 删除一张券，返回删除方式：从没被订单或核销记录引用过的物理删除（coupon_plans 随之级联）；
// 引用过的软删：打上删除时刻与操作人并停用，从后台默认列表消失，订单与核销明细照常显示原代码（用户 11-30 定，待拍板清单第 39 项）。
// 软删的券仍占着券码，不能新建同码的券。审计里留券码、名称与删除方式。
func (s *Service) DeleteCoupon(ctx context.Context, id uuid.UUID) (string, error) {
	var mode string
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		c, found, err := s.repo.CouponForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		if c.DeletedAt != nil {
			return ErrCouponDeleted
		}
		mode = DeletePurge
		switch err := s.repo.PurgeCoupon(ctx, id); {
		case err == nil:
		case errors.Is(err, repo.ErrCouponInUse):
			mode = DeleteSoft
			ok, err := s.repo.SoftDeleteCoupon(ctx, id, actorID(ctx), s.now())
			if err != nil {
				return err
			}
			if !ok {
				return ErrCouponDeleted
			}
		default:
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionDeleted,
			ResourceType: ResourceCoupon,
			ResourceID:   &id,
			Data:         map[string]any{"mode": mode, "code": c.Code, "name": c.Name, "status": c.Status},
		})
	})
	if err != nil {
		return "", err
	}
	return mode, nil
}

// fillDeletedBy 给已删除的券补「谁删的」邮箱（一条 SQL）；账号已删的留空。
func (s *Service) fillDeletedBy(ctx context.Context, rows []Coupon) error {
	ids := make([]uuid.UUID, 0)
	for _, c := range rows {
		if c.DeletedBy != nil {
			ids = append(ids, *c.DeletedBy)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	users, err := s.needUsers()
	if err != nil {
		return err
	}
	emails, err := users.Emails(ctx, ids)
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].DeletedBy == nil {
			continue
		}
		if e, ok := emails[*rows[i].DeletedBy]; ok {
			rows[i].DeletedByEmail = &e
		}
	}
	return nil
}

package service

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/giftcard/model"
	"github.com/aegispanel/aegis/internal/module/giftcard/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ErrTemplateDeleted 是改一个已删除的礼品卡模板（软删后不能再改、不能再删）。
var ErrTemplateDeleted = errs.Newf(errs.Conflict, "这个礼品卡已经删除了，不能再改")

// 删除方式：没用过的物理删除；用过的软删（留行并归档，兑换记录照常显示原名）。
const (
	DeletePurge = "purge"
	DeleteSoft  = "soft"
)

// DeletePreview 是删模板前给后台看的：会怎么删，以及引用它的批次、卡密与已兑换次数。
// 软删会归档：没兑换的卡密从此不能再兑换。
type DeletePreview struct {
	Mode     string
	Batches  int64
	Codes    int64
	Redeemed int64
}

// PreviewDeleteTemplate 删除前预检：在事务里试删一次（与真删同一条 DELETE，口径一致）再撤回，不改任何数据。
func (s *Service) PreviewDeleteTemplate(ctx context.Context, id uuid.UUID) (DeletePreview, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return DeletePreview{}, err
	}
	var out DeletePreview
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if _, err := s.lockLiveTemplate(ctx, id); err != nil {
			return err
		}
		refs, err := s.repo.TemplateRefCounts(ctx, id)
		if err != nil {
			return gcErr(err)
		}
		out = DeletePreview{Batches: refs.Batches, Codes: refs.Codes, Redeemed: refs.Redeemed}
		switch err := s.repo.PurgeTemplate(ctx, id); {
		case err == nil:
			out.Mode = DeletePurge
			return s.repo.RollbackPurge(ctx)
		case errors.Is(err, repo.ErrTemplateInUse):
			out.Mode = DeleteSoft
			return nil
		default:
			return gcErr(err)
		}
	})
	if err != nil {
		return DeletePreview{}, err
	}
	return out, nil
}

// DeleteTemplate 删除一个礼品卡模板，返回删除方式：从没生成过卡密、批次、兑换的物理删除（奖池随之级联）；
// 用过的软删：打上删除时刻与操作人并归档（不能再生成卡密，没兑换的卡密也不能再兑换），从后台默认列表消失，
// 兑换记录与用户的「我的礼品卡」照常显示原名（用户 11-30 定，待拍板清单第 39 项）。审计里留名称、卡型与删除方式。
func (s *Service) DeleteTemplate(ctx context.Context, id uuid.UUID) (string, error) {
	p, err := adminPrincipal(ctx)
	if err != nil {
		return "", err
	}
	var mode string
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		t, err := s.lockLiveTemplate(ctx, id)
		if err != nil {
			return err
		}
		mode = DeletePurge
		switch err := s.repo.PurgeTemplate(ctx, id); {
		case err == nil:
		case errors.Is(err, repo.ErrTemplateInUse):
			mode = DeleteSoft
			ok, err := s.repo.SoftDeleteTemplate(ctx, id, p.UserID, s.clock())
			if err != nil {
				return gcErr(err)
			}
			if !ok {
				return ErrTemplateDeleted
			}
		default:
			return gcErr(err)
		}
		return s.writeAudit(ctx, ActionTemplateDeleted, ResourceTemplate, &id, map[string]any{
			"mode": mode, "name": t.Name, "type": t.Type, "status": t.Status,
		})
	})
	if err != nil {
		return "", err
	}
	return mode, nil
}

// lockLiveTemplate 锁住一个没删除的模板；不存在回 404，已删除回 ErrTemplateDeleted。
func (s *Service) lockLiveTemplate(ctx context.Context, id uuid.UUID) (model.Template, error) {
	t, found, err := s.repo.TemplateByID(ctx, id, true)
	if err != nil {
		return model.Template{}, gcErr(err)
	}
	if !found {
		return model.Template{}, errs.New(errs.NotFound)
	}
	if t.DeletedAt != nil {
		return model.Template{}, ErrTemplateDeleted
	}
	return t, nil
}

// fillDeletedBy 给已删除的模板补「谁删的」邮箱（一条 SQL）；rows 与 out 一一对应，账号已删的留空。
func (s *Service) fillDeletedBy(ctx context.Context, rows []model.Template, out []Template) error {
	ids := make([]uuid.UUID, 0)
	for _, m := range rows {
		if m.DeletedBy != nil {
			ids = append(ids, *m.DeletedBy)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	emails, err := s.users.Emails(ctx, ids)
	if err != nil {
		return err
	}
	for i, m := range rows {
		if m.DeletedBy == nil {
			continue
		}
		if e, ok := emails[*m.DeletedBy]; ok {
			out[i].DeletedByEmail = &e
		}
	}
	return nil
}

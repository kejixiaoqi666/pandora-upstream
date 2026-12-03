package service

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/payment/model"
	"github.com/aegispanel/aegis/internal/module/payment/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

var (
	// ErrProviderDeleted 是改一个已删除的渠道（软删后不能再启停、编辑、删除）。
	ErrProviderDeleted = errs.Newf(errs.Conflict, "这个支付渠道已经删除了，不能再改")
	// errProviderBuiltin 是删线下收款渠道：后台「标记已支付」靠它记账，删不掉。
	errProviderBuiltin = errs.Newf(errs.Conflict, "线下收款是系统内置渠道，不能删除；不想让用户看到可以在渠道卡片上关掉")
)

// 删除方式：没用过的物理删除；用过的软删（留行并停收新单，订单与收款记录照常显示原名）。
const (
	DeletePurge = "purge"
	DeleteSoft  = "soft"
)

// FixProviderToggle 是「删不掉：去渠道卡片上关掉」的去处（前端据此给直达按钮）。
const FixProviderToggle = "billing.providers"

// ProviderDeletePreview 是删渠道前给后台看的：会怎么删、引用数，删不掉时的原因与该去哪改。
// PendingIntents 是还在等付款的支付意图：软删后它们照常能付、照常入账，只是不再收新单。
type ProviderDeletePreview struct {
	Mode           string
	Intents        int64
	PendingIntents int64
	Payments       int64
	Events         int64
	Blocked        bool
	Reason         string
	Fix            string
}

// PreviewDeleteProvider 删除前预检：在事务里试删一次（与真删同一条 DELETE，口径一致）再撤回，不改任何数据。
func (s *Service) PreviewDeleteProvider(ctx context.Context, code string) (ProviderDeletePreview, error) {
	var out ProviderDeletePreview
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockLiveProvider(ctx, code)
		if err != nil {
			return err
		}
		refs, err := s.repo.ProviderRefCounts(ctx, m.ID)
		if err != nil {
			return err
		}
		out = ProviderDeletePreview{Intents: refs.Intents, PendingIntents: refs.PendingIntents, Payments: refs.Payments, Events: refs.Events}
		if builtinProvider(m) {
			out.Blocked, out.Reason, out.Fix = true, errProviderBuiltin.Message, FixProviderToggle
			return nil
		}
		switch err := s.repo.PurgeProvider(ctx, m.ID); {
		case err == nil:
			out.Mode = DeletePurge
			return s.repo.RollbackPurgeProvider(ctx)
		case errors.Is(err, repo.ErrProviderInUse):
			out.Mode = DeleteSoft
			return nil
		default:
			return err
		}
	})
	if err != nil {
		return ProviderDeletePreview{}, err
	}
	return out, nil
}

// DeleteProvider 删除一个渠道，返回删除方式：从没有过支付意图、收款、回调事件的物理删除；用过的软删：
// 打上删除时刻与操作人并停收新单，从后台默认列表与用户端付款方式里消失，订单与收款记录照常显示原名
// （用户 11-30 定，待拍板清单第 39 项）。「启用」原样保留：在途的支付、迟到款、退款回调照常按这把密钥核对入账，
// 不因删除丢钱。线下收款是内置渠道，不能删。审计里留代码、名称与删除方式（不记凭据）。
func (s *Service) DeleteProvider(ctx context.Context, code string) (string, error) {
	var mode string
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockLiveProvider(ctx, code)
		if err != nil {
			return err
		}
		if builtinProvider(m) {
			return errProviderBuiltin
		}
		mode = DeletePurge
		switch err := s.repo.PurgeProvider(ctx, m.ID); {
		case err == nil:
		case errors.Is(err, repo.ErrProviderInUse):
			mode = DeleteSoft
			var by *uuid.UUID
			if p, ok := authn.From(ctx); ok && p.UserID != uuid.Nil {
				by = &p.UserID
			}
			ok, err := s.repo.SoftDeleteProvider(ctx, m.ID, by, s.now())
			if err != nil {
				return err
			}
			if !ok {
				return ErrProviderDeleted
			}
		default:
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionProviderDeleted,
			ResourceType: "payment_provider",
			ResourceID:   &m.ID,
			Data: map[string]any{
				"mode": mode, "code": m.Code, "adapter": m.Adapter, "display_name": m.DisplayName,
				"before": map[string]any{"enabled": m.Enabled, "accepting_new": m.AcceptingNew},
			},
		})
	})
	if err != nil {
		return "", err
	}
	return mode, nil
}

// ActionProviderDeleted 是删除渠道的审计动作。
const ActionProviderDeleted = "payment_provider.delete"

// lockLiveProvider 锁住一个没删除的渠道；不存在回 404，已删除回 ErrProviderDeleted。
// 用 FOR UPDATE（不是 LockProviderByCode 的 NO KEY UPDATE）：要删行，就得挡住同时插进来引用它的意图与事件。
func (s *Service) lockLiveProvider(ctx context.Context, code string) (model.Provider, error) {
	m, ok, err := s.repo.LockProviderForDelete(ctx, strings.TrimSpace(code))
	if err != nil {
		return model.Provider{}, err
	}
	if !ok {
		return model.Provider{}, errs.New(errs.NotFound)
	}
	if m.DeletedAt != nil {
		return model.Provider{}, ErrProviderDeleted
	}
	return m, nil
}

func builtinProvider(m model.Provider) bool {
	return m.Code == OfflineProviderCode || m.Adapter == AdapterOffline
}

// fillProviderDeletedBy 给已删除的渠道补「谁删的」邮箱（一条 SQL）；rows 与 out 一一对应，账号已删的留空。
func (s *Service) fillProviderDeletedBy(ctx context.Context, rows []model.Provider, out []ProviderView) error {
	ids := make([]uuid.UUID, 0)
	for _, m := range rows {
		if m.DeletedBy != nil {
			ids = append(ids, *m.DeletedBy)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	emails, err := s.identity.Emails(ctx, ids)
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

package service

// 挂靠账号（用户 12-04 定）：每份分销订阅挂一个普通用户账号，邮箱 = 分销商邮箱本地部分-六位编号@同域名，口令随机（12-04 第二轮起；之前 = 邮箱，后台命令 reseller reset-passwords 换掉），
// 邀请人 = 分销商。订阅仍记在分销商名下：扣款、续费、退款、销毁和分销中心的操作都不变，挂靠账号只用来按账号区分客户。
// 新开的在开通成功后当场补建；老订阅由分销中心「补建账号」或后台命令 reseller backfill-accounts 补上。同一套逻辑，可重复执行。

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"go.uber.org/zap"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// ActionAccountsLinked 是给分销订阅补建并挂上账号（一批一条）。
const ActionAccountsLinked = "reseller.accounts_linked"

// AccountsResult 是一次补建的结果：这次建了几个、还剩几份没挂（超过一批的上限要再点一次）。
type AccountsResult struct {
	Created   int
	Remaining int
}

// ensureAccounts 给 owner 名下还没挂靠账号的分销订阅建账号并挂上，一次最多 ordersvc.ResellerBatchMax 份；
// only 非空时只管这几份。并发补建撞了编号重来一次。
func (s *Service) ensureAccounts(ctx context.Context, owner uuid.UUID, only []uuid.UUID) (int, error) {
	var err error
	for range 2 {
		var n int
		n, err = s.ensureAccountsOnce(ctx, owner, only)
		if !errors.Is(err, identitysvc.ErrResellerAccountTaken) {
			return n, err
		}
	}
	return 0, err
}

func (s *Service) ensureAccountsOnce(ctx context.Context, owner uuid.UUID, only []uuid.UUID) (int, error) {
	ids, err := s.subs.ResellerUnlinked(ctx, owner, only, ordersvc.ResellerBatchMax)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	// 口令哈希在事务外算（Argon2 不占数据库连接）
	prepared, err := s.users.PrepareResellerAccounts(ctx, owner, len(ids))
	if err != nil {
		return 0, err
	}
	created := 0
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.LockAccounts(ctx, owner); err != nil {
			return err
		}
		// 拿锁后再看一遍：别的请求可能已经挂上了一部分
		todo, err := s.subs.ResellerUnlinked(ctx, owner, ids, len(ids))
		if err != nil || len(todo) == 0 {
			return err
		}
		accounts, err := s.users.InsertResellerAccounts(ctx, owner, prepared[:len(todo)])
		if err != nil {
			return err
		}
		for i, id := range todo {
			ok, err := s.subs.ResellerLinkAccount(ctx, owner, id, accounts[i].ID)
			if err != nil {
				return err
			}
			if !ok {
				return errs.Newf(errs.Conflict, "订阅状态变了，请刷新后重试")
			}
		}
		created = len(todo)
		return s.writeAudit(ctx, ActionAccountsLinked, resourceUser, owner, map[string]any{"count": created})
	})
	if err != nil {
		return 0, err
	}
	return created, nil
}

// EnsureAccounts 是分销中心的「补建账号」：给自己名下还没挂靠账号的分销订阅建账号（一次最多一批）。
func (s *Service) EnsureAccounts(ctx context.Context) (AccountsResult, error) {
	p, _, err := s.requireActive(ctx)
	if err != nil {
		return AccountsResult{}, err
	}
	n, err := s.ensureAccounts(ctx, p.UserID, nil)
	if err != nil {
		return AccountsResult{}, err
	}
	c, err := s.subs.ResellerCountsOf(ctx, p.UserID)
	if err != nil {
		return AccountsResult{}, err
	}
	return AccountsResult{Created: n, Remaining: c.Unlinked}, nil
}

// ensureOpenedAccounts 在开通成功后给这一批建挂靠账号。钱已经扣了、订阅已经开好，建号失败不回滚开通：
// 记一条警告，这几份留着没挂，分销中心会提示「补建账号」。
func (s *Service) ensureOpenedAccounts(ctx context.Context, owner uuid.UUID, ids []uuid.UUID) {
	if len(ids) == 0 {
		return
	}
	if _, err := s.ensureAccounts(ctx, owner, ids); err != nil {
		plog.From(ctx).Warn("分销新开订阅建挂靠账号失败，留待补建", zap.String("reseller_id", owner.String()), zap.Int("count", len(ids)), zap.Error(err))
	}
}

// BackfillReport 是后台命令补建一位分销商的结果。
type BackfillReport struct {
	ResellerID uuid.UUID
	Created    int
	Remaining  int
	Err        error
}

// BackfillAccounts 给全部分销商（不分状态）名下没挂靠账号的分销订阅补建账号（后台命令用，不看登录主体）。
// dryRun 只数不建。每位分销商一批批建到没有剩余；某位出错记下继续下一位。
func (s *Service) BackfillAccounts(ctx context.Context, dryRun bool) ([]BackfillReport, error) {
	owners, err := s.repo.AllResellerIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]BackfillReport, 0, len(owners))
	for _, owner := range owners {
		r := BackfillReport{ResellerID: owner}
		for {
			c, err := s.subs.ResellerCountsOf(ctx, owner)
			if err != nil {
				r.Err = err
				break
			}
			r.Remaining = c.Unlinked
			if dryRun || c.Unlinked == 0 {
				break
			}
			n, err := s.ensureAccounts(ctx, owner, nil)
			if err != nil {
				r.Err = err
				break
			}
			if n == 0 {
				break
			}
			r.Created += n
		}
		if r.Created > 0 || r.Remaining > 0 || r.Err != nil {
			out = append(out, r)
		}
	}
	return out, nil
}

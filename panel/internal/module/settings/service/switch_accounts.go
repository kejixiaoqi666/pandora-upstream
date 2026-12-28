package service

// 发布开关按账号先开（00237，xiaobai 12-18 定方向）：发布开关全站开着时对所有人开；全站关着时，只对名单里还 active 的账号开。
// 只有判断时手里有登录用户的发布开关收名单（accountScopedSwitches）；别的发布开关与降级开关只看全站值。
// 没有当前用户的地方（支付回调、后台任务、已建订单的结算与履约）照旧调 SwitchEnabled，只看全站值。

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/tx"
	"github.com/google/uuid"
)

// SwitchAccountsMax 是每个发布开关名单的账号上限。
const SwitchAccountsMax = 50

// accountScopedSwitches 是收名单的发布开关：判断时有当前登录用户（用户端商品列表、报价、建单、列支付方式与发起支付，分销商开卡），
// 或有确定的账号（分站按分销商本人读，客户免登录）。
// 不收的：旧版订阅地址（按令牌拉取，没有登录用户；为它先查令牌会让未登录请求在开关关着时也打到库）、
// 内鬼组与观察组（管理员对别人用的，订阅拉取按进程内快照判）。
var accountScopedSwitches = map[string]bool{
	SwitchReleaseNodeShop:          true,
	SwitchReleaseTrafficBoost:      true,
	SwitchReleaseOnchain:           true,
	SwitchReleaseResellerGiftCards:  true,
	SwitchReleaseResellerStorefront: true,
}

// AccountScoped 报告这个开关收不收账号名单。
func AccountScoped(code string) bool { return accountScopedSwitches[code] }

// SwitchAccount 是名单里的一个账号。Active 为假（停用、封禁、注销）的不算，留在名单里等管理员移出。
type SwitchAccount struct {
	UserID uuid.UUID
	Email  string
	Active bool
}

// AccountDirectory 是按邮箱找账号、批量读账号的查找面（identity 实现，app 层适配）。
type AccountDirectory interface {
	// AccountByEmail 按邮箱找账号；没有这个邮箱时 ok 为 false
	AccountByEmail(ctx context.Context, email string) (a SwitchAccount, ok bool, err error)
	// Accounts 批量读账号；不存在的 id 不在结果里
	Accounts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]SwitchAccount, error)
}

// UseAccountDirectory 接上账号查找（启动装配时调用，不并发安全）。
func (s *Service) UseAccountDirectory(d AccountDirectory) { s.accounts = d }

type accountsEntry struct {
	ids map[uuid.UUID]struct{}
	exp time.Time
}

// SwitchEnabledFor 是带当前用户的开关读法：开关开着，或者是收名单的发布开关、userID 在名单里且账号 active，就算开。
// userID 为 uuid.Nil 时只看全站值，同 SwitchEnabled。读出错时返回错误，调用方按关处理。
func (s *Service) SwitchEnabledFor(ctx context.Context, code string, userID uuid.UUID) (bool, error) {
	on, err := s.SwitchEnabled(ctx, code)
	if err != nil || on || userID == uuid.Nil || !AccountScoped(code) {
		return on, err
	}
	ids, err := s.activeSwitchAccounts(ctx, code)
	if err != nil {
		return false, err
	}
	_, ok := ids[userID]
	return ok, nil
}

// activeSwitchAccounts 读一个开关名单里还 active 的账号，缓存与失效同开关值（switches.go）：改名单提交后本进程立即失效并广播，
// 账号被停用、注销后最多 switchTTL 内不再算。
func (s *Service) activeSwitchAccounts(ctx context.Context, code string) (map[uuid.UUID]struct{}, error) {
	s.swMu.Lock()
	if e, ok := s.swAccts[code]; ok && s.now().Before(e.exp) {
		ids := e.ids
		s.swMu.Unlock()
		return ids, nil
	}
	gen := s.swGen
	s.swMu.Unlock()

	v, err, _ := s.swGroup.Do("accounts:"+code+"#"+strconv.FormatUint(gen, 10), func() (any, error) {
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), switchLoadTimeout)
		defer cancel()
		ids, err := s.store.SwitchAccountIDs(lctx, code)
		if err != nil {
			return nil, err
		}
		set := make(map[uuid.UUID]struct{}, len(ids))
		if len(ids) > 0 {
			if s.accounts == nil {
				return nil, errors.New("settings: 没接账号查找（AccountDirectory）")
			}
			found, err := s.accounts.Accounts(lctx, ids)
			if err != nil {
				return nil, err
			}
			for id, a := range found {
				if a.Active {
					set[id] = struct{}{}
				}
			}
		}
		s.swMu.Lock()
		if s.swGen == gen {
			s.swAccts[code] = accountsEntry{ids: set, exp: s.now().Add(switchTTL)}
		}
		s.swMu.Unlock()
		return set, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(map[uuid.UUID]struct{}), nil
}

// switchAccountLists 读全部名单给后台列表：按开关分组，组内按加入先后。
func (s *Service) switchAccountLists(ctx context.Context) (map[string][]SwitchAccount, error) {
	rows, err := s.store.ListSwitchAccounts(ctx)
	if err != nil || len(rows) == 0 {
		return map[string][]SwitchAccount{}, err
	}
	if s.accounts == nil {
		return nil, errors.New("settings: 没接账号查找（AccountDirectory）")
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	found, err := s.accounts.Accounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := map[string][]SwitchAccount{}
	for _, r := range rows {
		a, ok := found[r.UserID]
		if !ok {
			a = SwitchAccount{UserID: r.UserID}
		}
		out[r.SwitchCode] = append(out[r.SwitchCode], a)
	}
	return out, nil
}

var errNotAccountScoped = errs.Newf(errs.Conflict, "这个开关只能全站开或关，不能按账号开放")

// AddSwitchAccount 按邮箱把账号加进发布开关的名单并写审计；已在名单里什么都不做。
func (s *Service) AddSwitchAccount(ctx context.Context, code, email string) error {
	if !AccountScoped(code) {
		return errNotAccountScoped
	}
	email = strings.TrimSpace(email)
	if email == "" {
		return errs.Invalid(map[string]string{"email": "必填"})
	}
	if s.accounts == nil {
		return errs.Wrap(errs.Internal, errors.New("settings: 没接账号查找（AccountDirectory）"))
	}
	a, ok, err := s.accounts.AccountByEmail(ctx, email)
	if err != nil {
		return err
	}
	if !ok {
		return errs.Invalid(map[string]string{"email": "没有这个邮箱的账号"})
	}
	if !a.Active {
		return errs.Invalid(map[string]string{"email": "这个账号已停用或注销，不能加入"})
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		sw, ok, err := s.store.LockSwitch(ctx, code)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		inserted, err := s.store.InsertSwitchAccount(ctx, code, a.UserID, actorID(ctx))
		if err != nil || !inserted {
			return err
		}
		// 开关行锁着，并发的加入排队，数到的是加上这一个之后的人数；超了整笔回滚
		n, err := s.store.CountSwitchAccounts(ctx, code)
		if err != nil {
			return err
		}
		if n > SwitchAccountsMax {
			return errs.Invalid(map[string]string{"email": "每个开关最多 " + strconv.Itoa(SwitchAccountsMax) + " 个账号"})
		}
		if err := s.writeAudit(ctx, auditSwitchAccountAdd, auditResourceSwitch, map[string]any{
			"code":    code,
			"user_id": a.UserID.String(),
			"email":   a.Email,
		}); err != nil {
			return err
		}
		s.switchAccountsChanged(ctx, code, sw.Enabled)
		return nil
	})
}

// RemoveSwitchAccount 把账号移出发布开关的名单并写审计；本来就不在名单里什么都不做。按 user_id 移，注销后改了邮箱的账号也能移出。
func (s *Service) RemoveSwitchAccount(ctx context.Context, code string, userID uuid.UUID) error {
	if !AccountScoped(code) {
		return errNotAccountScoped
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		sw, ok, err := s.store.LockSwitch(ctx, code)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		deleted, err := s.store.DeleteSwitchAccount(ctx, code, userID)
		if err != nil || !deleted {
			return err
		}
		data := map[string]any{"code": code, "user_id": userID.String()}
		if s.accounts != nil {
			if found, err := s.accounts.Accounts(ctx, []uuid.UUID{userID}); err == nil {
				data["email"] = found[userID].Email
			}
		}
		if err := s.writeAudit(ctx, auditSwitchAccountRemove, auditResourceSwitch, data); err != nil {
			return err
		}
		s.switchAccountsChanged(ctx, code, sw.Enabled)
		return nil
	})
}

// switchAccountsChanged 在名单改动提交后失效各进程的开关缓存，并让后台页面刷新（开关值没变，推的是当前值）。
func (s *Service) switchAccountsChanged(ctx context.Context, code string, enabled bool) {
	tx.AfterCommit(ctx, SwitchChannel, func(ctx context.Context) {
		s.InvalidateSwitches()
		s.publishSwitchChange(ctx)
	})
	s.switchChanged(ctx, code, enabled)
}

package service

// 分销挂靠账号：以前分销中心给每份分销订阅建过一个普通用户账号（邮箱 = 分销商邮箱本地部分-六位编号@同域名，
// 邀请人 = 分销商，referrals.channel = reseller）。12-30 起不再新建，这里只管已建的：看口令、改口令、换随机口令、到期注销。
// 口令明文加密存一份（reseller_account_passwords，00214）给分销商查看、导出；客户自己改密后那一行被删，分销中心显示「客户已改密」。

import (
	"context"
	"crypto/rand"
	"math/big"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// resellerPasswordAlphabet 是随机口令的字符：去掉容易看错的 0/o/1/l/i，方便客户手抄。
const resellerPasswordAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// resellerPasswordLen 是随机口令长度（31 个字符 × 12 位 ≈ 59 比特）。
const resellerPasswordLen = 12

// RandomResellerPassword 生成一个随机口令：小写字母与数字，保证两类都有（过得了口令策略）。
func RandomResellerPassword() (string, error) {
	for {
		b := make([]byte, resellerPasswordLen)
		max := big.NewInt(int64(len(resellerPasswordAlphabet)))
		for i := range b {
			n, err := rand.Int(rand.Reader, max)
			if err != nil {
				return "", err
			}
			b[i] = resellerPasswordAlphabet[n.Int64()]
		}
		if validatePassword(string(b), false) == nil {
			return string(b), nil
		}
	}
}

// resellerPasswordAAD 是挂靠账号口令密文的附加数据：绑死账号，密文挪到别的账号上解不开。
func resellerPasswordAAD(userID uuid.UUID) []byte {
	return []byte("reseller-account-password:" + userID.String())
}

// sealResellerPassword 加密挂靠账号的口令。
func (s *Service) sealResellerPassword(userID uuid.UUID, password string) ([]byte, error) {
	sealer, err := s.keys.Sealer()
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err)
	}
	enc, err := sealer.Seal([]byte(password), resellerPasswordAAD(userID))
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err)
	}
	return enc, nil
}

// hashResellerPassword 在哈希闸门里算口令哈希。
func (s *Service) hashResellerPassword(ctx context.Context, password string) (string, error) {
	release, err := s.hasher.acquire(ctx, authn.AudiencePublic)
	if err != nil {
		return "", err
	}
	phc, err := hashPHC(password)
	release()
	if err != nil {
		return "", errs.Wrap(errs.Internal, err)
	}
	return phc, nil
}

// ActionPasswordSetByReseller 是分销商在分销中心给挂靠账号改口令（自设或重新随机）。
const ActionPasswordSetByReseller = "user.password_set_by_reseller"

type systemActorKey struct{}

// systemActorCtx 让 ctx 以「系统」身份调用注销、彻底删除（只有 PurgeResellerAccount 用）：去掉登录主体与请求来源 IP
// （与 payment 的 systemActorCtx 同一种写法），审计、账本、订阅事件都记 system；再打上本包私有的标记，注销链路据此改调
// order、commission 的系统身份入口。标记的键是未导出类型，包外构造不出来：匿名 ctx 进 DeleteUser、PurgeUser 照样 401。
func systemActorCtx(ctx context.Context) context.Context {
	ctx = authn.With(ctx, authn.Principal{})
	ctx = reqmeta.With(ctx, reqmeta.Meta{})
	return context.WithValue(ctx, systemActorKey{}, true)
}

// isSystemActor 是 ctx 是否经 systemActorCtx 标成系统身份。
func isSystemActor(ctx context.Context) bool {
	sys, _ := ctx.Value(systemActorKey{}).(bool)
	return sys
}

// actingUser 是发起操作的用户 id；系统身份（systemActorCtx）回 uuid.Nil，没登录回 401。
func (s *Service) actingUser(ctx context.Context) (uuid.UUID, error) {
	if isSystemActor(ctx) {
		return uuid.Nil, nil
	}
	p, err := principal(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	return p.UserID, nil
}

// ResellerAccountInfo 是分销中心看到的一个挂靠账号。
type ResellerAccountInfo struct {
	Status      string
	LastLoginAt *time.Time
	// Password 是分销商能看到的口令；客户自己改过密、或账号已注销时为空串
	Password string
}

// ResellerAccountInfos 批量取挂靠账号的状态、最近登录与分销商能看到的口令（调用方先确认这些账号挂在他名下）。
func (s *Service) ResellerAccountInfos(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]ResellerAccountInfo, error) {
	out := make(map[uuid.UUID]ResellerAccountInfo, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	users, err := s.repo.UsersByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	encs, err := s.repo.ResellerPasswords(ctx, ids)
	if err != nil {
		return nil, err
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err)
	}
	for _, u := range users {
		info := ResellerAccountInfo{Status: u.Status, LastLoginAt: u.LastLoginAt}
		if enc, ok := encs[u.ID]; ok && u.Status != StatusDeleted {
			if plain, err := sealer.Open(enc, resellerPasswordAAD(u.ID)); err == nil {
				info.Password = string(plain)
			}
		}
		out[u.ID] = info
	}
	return out, nil
}

// SetResellerAccountPassword 是分销中心给挂靠账号改口令：password 为空就重新随机生成；自设的按口令策略校验。
// 换哈希、存一份密文给分销商看、踢掉这个账号的全部登录，写审计。调用方（reseller）先核对账号挂在他名下的分销订阅上。返回新口令。
func (s *Service) SetResellerAccountPassword(ctx context.Context, resellerID, accountID uuid.UUID, password string) (string, error) {
	password, _, err := s.setResellerAccountPassword(ctx, resellerID, accountID, password, nil)
	return password, err
}

// setResellerAccountPassword 是 SetResellerAccountPassword 的本体。expectPHC 非空时只在「口令还是 *expectPHC、分销中心还没存口令」时才换：
// 锁住用户行与口令行后复核，任一变了（客户在调用方读出旧口令之后自己改了密，或分销商刚给它设过口令）就什么都不写、回 changed=false。
// 锁序：用户行（FOR NO KEY UPDATE）→ 口令行（FOR UPDATE），与原来先锁用户行、再写口令一致；客户自己改密只锁口令行（带旧值条件），
// 抢先提交的这里复核看得到，排在后面的等这里提交后旧值对不上、回 409，不会互相盖掉。
func (s *Service) setResellerAccountPassword(ctx context.Context, resellerID, accountID uuid.UUID, password string, expectPHC *string) (string, bool, error) {
	if password == "" {
		var err error
		if password, err = RandomResellerPassword(); err != nil {
			return "", false, errs.Wrap(errs.Internal, err)
		}
	}
	if err := validatePassword(password, false); err != nil {
		return "", false, err
	}
	phc, err := s.hashResellerPassword(ctx, password)
	if err != nil {
		return "", false, err
	}
	changed := false
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		u, ok, err := s.repo.LockUser(ctx, accountID)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		if u.Status == StatusDeleted {
			return errAccountDeleted()
		}
		staff, err := s.isStaff(ctx, accountID)
		if err != nil {
			return err
		}
		if staff {
			return errs.New(errs.Forbidden)
		}
		if expectPHC != nil {
			cur, ok, err := s.repo.LockPasswordHash(ctx, accountID)
			if err != nil {
				return err
			}
			if !ok || cur != *expectPHC {
				return nil // 读出之后口令被改过：客户的新口令不动
			}
			encs, err := s.repo.ResellerPasswords(ctx, []uuid.UUID{accountID})
			if err != nil {
				return err
			}
			if _, stored := encs[accountID]; stored {
				return nil // 已经存过分销中心的口令（不是旧规则的账号了）
			}
		}
		// 先写口令（会顺手删掉旧密文），再存新密文
		if err := s.repo.UpsertPassword(ctx, accountID, phc); err != nil {
			return err
		}
		enc, err := s.sealResellerPassword(accountID, password)
		if err != nil {
			return err
		}
		if err := s.repo.SetResellerPassword(ctx, accountID, enc); err != nil {
			return err
		}
		revoker, err := s.needRevoker()
		if err != nil {
			return err
		}
		if err := revoker.RevokeUser(ctx, accountID, ""); err != nil {
			return err
		}
		changed = true
		return s.writeAudit(ctx, auditsvc.Event{
			Action:       ActionPasswordSetByReseller,
			ResourceType: ResourceUser,
			ResourceID:   &accountID,
			Data:         map[string]any{"reseller_id": resellerID.String(), "sessions_revoked": true},
		})
	})
	if err != nil {
		return "", false, err
	}
	return password, changed, nil
}

// ResetDefaultResellerPassword 给 12-04 之前建的挂靠账号换随机口令：那批口令 = 邮箱，只有口令仍是邮箱、分销中心还没存口令的才换；
// 客户自己改过的、已注销的不动（回 false）；读出旧口令之后客户才改的，写入时复核到也不动。后台命令 reseller reset-passwords 用。
func (s *Service) ResetDefaultResellerPassword(ctx context.Context, resellerID, accountID uuid.UUID) (bool, error) {
	encs, err := s.repo.ResellerPasswords(ctx, []uuid.UUID{accountID})
	if err != nil {
		return false, err
	}
	if _, ok := encs[accountID]; ok {
		return false, nil
	}
	c, ok, err := s.repo.CredentialByID(ctx, accountID)
	if err != nil || !ok || c.Status == StatusDeleted || c.PHC == nil {
		return false, err
	}
	release, err := s.hasher.acquire(ctx, authn.AudiencePublic)
	if err != nil {
		return false, err
	}
	same, _, err := verifyPHC(c.Email, *c.PHC)
	release()
	if err != nil || !same {
		return false, nil
	}
	// 验证在事务外（Argon2 不占数据库连接）；写入时在事务里复核口令仍是刚验过的这个、分销中心还没存口令，变了就跳过
	phc := *c.PHC
	_, changed, err := s.setResellerAccountPassword(ctx, resellerID, accountID, "", &phc)
	if err != nil {
		return false, err
	}
	return changed, nil
}

// PurgeResellerAccount 以系统身份彻底删除一个挂靠账号（分销订阅到期满 30 天自动注销用，reseller 的 sweepOne 在关订阅的同一事务里调），
// 与后台「彻底删除」同一条路：注销、匿名化、清掉名下非账务数据，订单与账本保留。账号名下还有他自己的生效订阅或余额时照常拒绝（不替他作废）；
// 佣金不替他处理：有在途提现、冻结中的条目或可提现佣金时 409（commission 的 CheckForSystemDeletion）。审计记 system。
// 若并发清理已先一步注销掉该账号（或账号已不存在），锁行复核后跳过并回 purged=false，避免重复写审计和重复计入清理数。
func (s *Service) PurgeResellerAccount(ctx context.Context, accountID uuid.UUID, reason string) (bool, error) {
	var purged bool
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		u, ok, err := s.repo.LockUser(ctx, accountID)
		if err != nil {
			return err
		}
		if !ok || u.Status == StatusDeleted {
			return nil
		}
		if _, err := s.PurgeUser(systemActorCtx(ctx), accountID, reason); err != nil {
			return err
		}
		purged = true
		return nil
	})
	return purged, err
}

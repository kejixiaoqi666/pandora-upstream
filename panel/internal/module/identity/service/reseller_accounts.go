package service

// 分销挂靠账号：分销中心给每份分销订阅建一个普通用户账号，邮箱 = 分销商邮箱本地部分-六位编号@同域名
// （编号按分销商各自递增，已被占用的跳过），口令随机生成（用户 12-04 第二轮定，之前是口令 = 邮箱），邀请人 = 分销商（referrals，channel=reseller）。
// 口令明文加密存一份（reseller_account_passwords，00214）给分销商查看、导出；客户自己改密后那一行被删，分销中心显示「客户已改密」。
// 分两步：Prepare 在事务外定邮箱、生成口令、算哈希（Argon2 不占数据库连接）；Insert 在调用方的事务里建账号与邀请关系。

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/identity/model"
	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// ResellerAccountChannel 是挂靠账号邀请关系的渠道（referrals.channel）。
const ResellerAccountChannel = "reseller"

// resellerAccountDigits 是编号至少几位（不足补零）。
const resellerAccountDigits = 6

// ErrResellerAccountTaken 是准备好的邮箱在写入时已被别人注册（并发）：调用方重新 Prepare 再来一次。
var ErrResellerAccountTaken = errs.Newf(errs.Conflict, "挂靠账号邮箱被占用，请重试")

// PreparedAccount 是一个待建的挂靠账号：邮箱、随机口令与它的哈希（口令密文要绑账号 id，建号时再封）。
type PreparedAccount struct {
	Email    string
	phc      string
	password string
}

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

// ResellerAccount 是建好的挂靠账号。
type ResellerAccount struct {
	ID    uuid.UUID
	Email string
}

// resellerAccountEmail 拼第 n 个挂靠账号的邮箱。
func resellerAccountEmail(local, domain string, n int) string {
	return fmt.Sprintf("%s-%0*d@%s", local, resellerAccountDigits, n, domain)
}

// resellerAccountNumber 从已有邮箱里认出编号（local-数字@domain），认不出回 0。
func resellerAccountNumber(email, local, domain string) int {
	prefix, suffix := strings.ToLower(local+"-"), strings.ToLower("@"+domain)
	e := strings.ToLower(email)
	if !strings.HasPrefix(e, prefix) || !strings.HasSuffix(e, suffix) {
		return 0
	}
	digits := e[len(prefix) : len(e)-len(suffix)]
	if len(digits) < resellerAccountDigits {
		return 0
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// PrepareResellerAccounts 给分销商 resellerID 定 n 个新挂靠账号的邮箱并算好口令哈希（不写库、不占事务）。
// 编号从他已有的最大编号往后接；拼出的邮箱不合规（本地部分太长等）回 400。
func (s *Service) PrepareResellerAccounts(ctx context.Context, resellerID uuid.UUID, n int) ([]PreparedAccount, error) {
	if n <= 0 {
		return nil, nil
	}
	u, ok, err := s.repo.UserByID(ctx, resellerID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errs.New(errs.NotFound)
	}
	at := strings.LastIndexByte(u.Email, '@')
	if at <= 0 {
		return nil, errEmailInvalid()
	}
	local, domain := u.Email[:at], u.Email[at+1:]
	taken, err := s.repo.EmailsByAffix(ctx, local+"-", "@"+domain, 100000)
	if err != nil {
		return nil, err
	}
	next := 1
	for _, e := range taken {
		next = max(next, resellerAccountNumber(e, local, domain)+1)
	}
	out := make([]PreparedAccount, 0, n)
	for i := range n {
		email := normalizeEmail(resellerAccountEmail(local, domain, next+i))
		if !ValidEmail(email) || reservedEmail(email) {
			return nil, errEmailInvalid()
		}
		password, err := RandomResellerPassword()
		if err != nil {
			return nil, errs.Wrap(errs.Internal, err)
		}
		phc, err := s.hashResellerPassword(ctx, password)
		if err != nil {
			return nil, err
		}
		out = append(out, PreparedAccount{Email: email, phc: phc, password: password})
	}
	return out, nil
}

// InsertResellerAccounts 在 ctx 的事务里（没有就自己开）建准备好的挂靠账号：普通 active 账号、邮箱视为已验证、
// 随机口令（密文另存一份给分销商看）、邀请人 = 分销商，各写一条审计（via=reseller）。任一邮箱已被注册回 ErrResellerAccountTaken（整批回滚）。
func (s *Service) InsertResellerAccounts(ctx context.Context, resellerID uuid.UUID, prepared []PreparedAccount) ([]ResellerAccount, error) {
	out := make([]ResellerAccount, 0, len(prepared))
	channel := ResellerAccountChannel
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		for _, p := range prepared {
			if p.phc == "" {
				return errs.Wrap(errs.Internal, errors.New("identity: 挂靠账号没有口令哈希"))
			}
			now := s.now()
			u := model.User{Email: p.Email, Status: StatusActive, EmailVerifiedAt: &now}
			if err := s.repo.InsertUser(ctx, &u); err != nil {
				if errors.Is(err, repo.ErrDuplicate) {
					return ErrResellerAccountTaken
				}
				return err
			}
			if err := s.markReregistered(ctx, u.ID, u.Email); err != nil {
				return err
			}
			if err := s.repo.UpsertPassword(ctx, u.ID, p.phc); err != nil {
				return err
			}
			enc, err := s.sealResellerPassword(u.ID, p.password)
			if err != nil {
				return err
			}
			if err := s.repo.SetResellerPassword(ctx, u.ID, enc); err != nil {
				return err
			}
			if err := s.repo.InsertReferral(ctx, &model.Referral{
				RefereeUserID: u.ID, ReferrerUserID: resellerID, Channel: &channel,
			}); err != nil {
				return err
			}
			if err := s.writeAudit(ctx, auditsvc.Event{
				Action:       ActionCreated,
				ResourceType: ResourceUser,
				ResourceID:   &u.ID,
				Data:         map[string]any{"via": "reseller", "reseller_id": resellerID.String()},
			}); err != nil {
				return err
			}
			out = append(out, ResellerAccount{ID: u.ID, Email: u.Email})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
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

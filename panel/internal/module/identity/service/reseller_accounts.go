package service

// 分销挂靠账号：分销中心给每份分销订阅建一个普通用户账号，邮箱 = 分销商邮箱本地部分-六位编号@同域名
// （编号按分销商各自递增，已被占用的跳过），口令 = 邮箱本身（用户 12-04 定），邀请人 = 分销商（referrals，channel=reseller）。
// 分两步：Prepare 在事务外定邮箱、算口令哈希（Argon2 不占数据库连接）；Insert 在调用方的事务里建账号与邀请关系。

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/identity/model"
	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/db"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ResellerAccountChannel 是挂靠账号邀请关系的渠道（referrals.channel）。
const ResellerAccountChannel = "reseller"

// resellerAccountDigits 是编号至少几位（不足补零）。
const resellerAccountDigits = 6

// ErrResellerAccountTaken 是准备好的邮箱在写入时已被别人注册（并发）：调用方重新 Prepare 再来一次。
var ErrResellerAccountTaken = errs.Newf(errs.Conflict, "挂靠账号邮箱被占用，请重试")

// PreparedAccount 是一个待建的挂靠账号：邮箱与口令哈希（口令 = 邮箱）。
type PreparedAccount struct {
	Email string
	phc   string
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
	taken, err := s.repo.EmailsLike(ctx, db.EscapeLike(local+"-")+"%@"+db.EscapeLike(domain), 100000)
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
		release, err := s.hasher.acquire(ctx, authn.AudiencePublic)
		if err != nil {
			return nil, err
		}
		phc, err := hashPHC(email)
		release()
		if err != nil {
			return nil, errs.Wrap(errs.Internal, err)
		}
		out = append(out, PreparedAccount{Email: email, phc: phc})
	}
	return out, nil
}

// InsertResellerAccounts 在 ctx 的事务里（没有就自己开）建准备好的挂靠账号：普通 active 账号、邮箱视为已验证、
// 口令 = 邮箱、邀请人 = 分销商，各写一条审计（via=reseller）。任一邮箱已被注册回 ErrResellerAccountTaken（整批回滚）。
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

package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"time"
	"unicode/utf8"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/auth/model"
	"github.com/aegispanel/aegis/internal/module/auth/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// AI 运维令牌（MCP）：管理员在后台建，交给 AI 客户端经 POST /v1/mcp 调后台接口。
// 明文 = 前缀 + 32 字节随机串（base64url），只在创建时回一次；库里只存 SHA-256。
// 每次用都重新核对：没吊销、没到期、建令牌时记下的凭据纪元没变（改密、停用、取消管理员都会推进它）、人还在管理员名单里且账号 active。

// 令牌明文的前缀；鉴权中间件认这两个前缀，不把它们当登录会话的访问令牌校验。
const (
	// APITokenPrefix 是只读、可写令牌的前缀。
	APITokenPrefix = "pdmcp_"
	// SupportTokenPrefix 是客服令牌的前缀。单用一个：不认识 support 范围的旧程序会把它当只读放行，
	// 前缀不同，程序回滚后旧程序直接回 401，不会让客服令牌读到整个后台。
	SupportTokenPrefix = "pdsup_"
)

// HasAPITokenPrefix 报告 s 是不是 AI 令牌的样子（只看前缀，不校验）。
func HasAPITokenPrefix(s string) bool {
	return strings.HasPrefix(s, APITokenPrefix) || strings.HasPrefix(s, SupportTokenPrefix)
}

// apiTokenPrefixFor 是某个范围的令牌该用的前缀。
func apiTokenPrefixFor(scope string) string {
	if scope == authn.ScopeSupport {
		return SupportTokenPrefix
	}
	return APITokenPrefix
}

// 审计动作。
const (
	ActionAPITokenCreated = "admin.api_token_created"
	ActionAPITokenRevoked = "admin.api_token_revoked"
)

const (
	// APITokenMaxLive 是一个管理员同时在用（没吊销、没到期）的令牌上限。
	APITokenMaxLive = 10
	// APITokenMaxDays 是令牌最长有效天数；令牌必须有到期日。
	APITokenMaxDays = 90
	// apiTokenNameMax 是令牌名的字数上限（与迁移 00259 的 CHECK 同值）。
	apiTokenNameMax = 40
	// apiTokenKeepDead 是已吊销、已到期的令牌在列表里留多久，之后建新令牌时顺手删掉。
	apiTokenKeepDead = 30 * 24 * time.Hour
	// apiTokenTouchEvery 是最近使用时间的写入间隔（读路径不每次都写库）。
	apiTokenTouchEvery = time.Minute
)

var errAPITokenInvalid = errs.Newf(errs.Unauthorized, "AI 运维令牌无效、已吊销或已过期")

// tokenStore 是令牌对 repo 的要求；*repo.Repo 实现它。
type tokenStore interface {
	LockAdminRow(ctx context.Context, userID uuid.UUID) (bool, error)
	CountLiveAPITokens(ctx context.Context, userID uuid.UUID, now time.Time) (int64, error)
	PurgeDeadAPITokens(ctx context.Context, userID uuid.UUID, before time.Time) error
	InsertAPIToken(ctx context.Context, t *model.APIToken) error
	APITokens(ctx context.Context) ([]model.APIToken, error)
	APITokenByHash(ctx context.Context, hash []byte) (model.APIToken, bool, error)
	RevokeAPIToken(ctx context.Context, id uuid.UUID, now time.Time) (model.APIToken, bool, error)
	TouchAPIToken(ctx context.Context, id uuid.UUID, now, since time.Time) error
}

var _ tokenStore = (*repo.Repo)(nil)

// CreateAPITokenInput 是建令牌的输入。
type CreateAPITokenInput struct {
	Name  string
	Scope string
	Days  int
}

// APIToken 是令牌列表的一行（不含明文与哈希）。
type APIToken struct {
	ID         uuid.UUID
	UserID     uuid.UUID
	OwnerEmail string
	Name       string
	Scope      string
	Tail       string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// CreateAPIToken 给当前登录的管理员建一个令牌，返回这一行与明文（明文只有这一次）。
// 只认登录会话：令牌自己不能建令牌（后台引擎的令牌闸也拦着 /api-tokens）。
func (s *Service) CreateAPIToken(ctx context.Context, in CreateAPITokenInput) (APIToken, string, error) {
	p, ok := authn.From(ctx)
	if !ok || p.Audience != authn.AudienceAdmin || p.TokenScope != "" || p.SessionID == "" {
		return APIToken{}, "", errs.Newf(errs.Forbidden, "只能在登录后台时建 AI 运维令牌")
	}
	name := strings.TrimSpace(in.Name)
	fields := map[string]string{}
	switch n := utf8.RuneCountInString(name); {
	case n == 0:
		fields["name"] = "请填写名称"
	case n > apiTokenNameMax:
		fields["name"] = "名称最多 40 个字"
	case strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		fields["name"] = "名称不能含控制字符"
	}
	switch in.Scope {
	case authn.ScopeRead, authn.ScopeWrite, authn.ScopeSupport:
	default:
		fields["scope"] = "请选择只读、可写或客服"
	}
	if in.Days < 1 || in.Days > APITokenMaxDays {
		fields["days"] = "有效期在 1 到 90 天之间"
	}
	if len(fields) > 0 {
		return APIToken{}, "", errs.Invalid(fields)
	}

	raw := make([]byte, secretBytes)
	if _, err := rand.Read(raw); err != nil {
		return APIToken{}, "", errs.Wrap(errs.Internal, err)
	}
	plain := apiTokenPrefixFor(in.Scope) + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(plain))
	now := s.now()
	row := model.APIToken{
		UserID:    p.UserID,
		Name:      name,
		Scope:     in.Scope,
		TokenHash: sum[:],
		TokenTail: plain[len(plain)-4:],
		CreatedAt: now,
		ExpiresAt: now.Add(time.Duration(in.Days) * 24 * time.Hour),
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		isAdmin, err := s.tokens.LockAdminRow(ctx, p.UserID)
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		if !isAdmin {
			return errs.Newf(errs.Forbidden, "只有管理员能建 AI 运维令牌")
		}
		// 在管理员行锁里核会话、取它的纪元：与 revokeSessions（先推进纪元、再拿这把锁吊销令牌）排成先后
		epoch, ok, err := s.sessions.sessionEpoch(ctx, p.SessionID, p.UserID, authn.AudienceAdmin)
		if err != nil {
			return errs.Wrap(errs.Unavailable, err)
		}
		if !ok {
			return errSessionInvalid
		}
		row.Epoch = epoch
		if err := s.tokens.PurgeDeadAPITokens(ctx, p.UserID, now.Add(-apiTokenKeepDead)); err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		n, err := s.tokens.CountLiveAPITokens(ctx, p.UserID, now)
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		if n >= APITokenMaxLive {
			return errs.Newf(errs.Conflict, "每人最多 10 个在用的令牌，先吊销不用的")
		}
		if err := s.tokens.InsertAPIToken(ctx, &row); err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionAPITokenCreated,
			ResourceType: "api_token",
			ResourceID:   &row.ID,
			Data: map[string]any{
				"name": row.Name, "scope": row.Scope, "token_tail": row.TokenTail,
				"expires_at": row.ExpiresAt.UTC().Format(time.RFC3339),
			},
		})
	})
	if err != nil {
		return APIToken{}, "", err
	}
	out := toAPIToken(row)
	if u, err := s.users.Get(ctx, p.UserID); err == nil {
		out.OwnerEmail = u.Email
	}
	return out, plain, nil
}

// APITokens 列出全部管理员的令牌（新的在前）：后台不分权限，谁都能看、能吊销别人的。
func (s *Service) APITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.tokens.APITokens(ctx)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err)
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	users, err := s.users.GetMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]APIToken, len(rows))
	for i, r := range rows {
		out[i] = toAPIToken(r)
		out[i].OwnerEmail = users[r.UserID].Email
	}
	return out, nil
}

// RevokeAPIToken 吊销一个令牌，当场生效（每次用都查库）。不存在或已吊销回 404。
func (s *Service) RevokeAPIToken(ctx context.Context, id uuid.UUID) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		row, ok, err := s.tokens.RevokeAPIToken(ctx, id, s.now())
		if err != nil {
			return errs.Wrap(errs.Internal, err)
		}
		if !ok {
			return errs.Newf(errs.NotFound, "令牌不存在或已吊销")
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionAPITokenRevoked,
			ResourceType: "api_token",
			ResourceID:   &row.ID,
			Data:         map[string]any{"name": row.Name, "scope": row.Scope, "owner_id": row.UserID.String()},
		})
	})
}

// AuthenticateAPIToken 校验 AI 运维令牌明文，返回令牌的 id 与要放进请求的主体（后台域、TokenScope 是令牌范围、没有会话）。
// 任何一项对不上都回同一个 401；Redis 读不到纪元回 503（鉴权失败即关）。
func (s *Service) AuthenticateAPIToken(ctx context.Context, plain string) (uuid.UUID, authn.Principal, error) {
	if !HasAPITokenPrefix(plain) {
		return uuid.Nil, authn.Principal{}, errAPITokenInvalid
	}
	// 两个前缀一样长
	b, err := base64.RawURLEncoding.DecodeString(plain[len(APITokenPrefix):])
	if err != nil || len(b) != secretBytes {
		return uuid.Nil, authn.Principal{}, errAPITokenInvalid
	}
	sum := sha256.Sum256([]byte(plain))
	row, found, err := s.tokens.APITokenByHash(ctx, sum[:])
	if err != nil {
		return uuid.Nil, authn.Principal{}, errs.Wrap(errs.Unavailable, err)
	}
	now := s.now()
	if !found || row.RevokedAt != nil || !now.Before(row.ExpiresAt) || !strings.HasPrefix(plain, apiTokenPrefixFor(row.Scope)) {
		return uuid.Nil, authn.Principal{}, errAPITokenInvalid
	}
	epoch, err := s.sessions.epoch(ctx, row.UserID)
	if err != nil {
		return uuid.Nil, authn.Principal{}, errs.Wrap(errs.Unavailable, err)
	}
	if epoch != row.Epoch {
		return uuid.Nil, authn.Principal{}, errAPITokenInvalid
	}
	isAdmin, err := s.store.IsAdmin(ctx, row.UserID)
	if err != nil {
		return uuid.Nil, authn.Principal{}, errs.Wrap(errs.Unavailable, err)
	}
	if !isAdmin {
		return uuid.Nil, authn.Principal{}, errAPITokenInvalid
	}
	u, err := s.users.Get(ctx, row.UserID)
	if err != nil {
		if errs.As(err).Code == errs.NotFound {
			return uuid.Nil, authn.Principal{}, errAPITokenInvalid
		}
		return uuid.Nil, authn.Principal{}, errs.Wrap(errs.Unavailable, err)
	}
	if u.Status != UserStatusActive {
		return uuid.Nil, authn.Principal{}, errAPITokenInvalid
	}
	if err := s.tokens.TouchAPIToken(ctx, row.ID, now, now.Add(-apiTokenTouchEvery)); err != nil {
		plog.From(ctx).Warn("记 AI 运维令牌最近使用时间失败", zap.String("token_id", row.ID.String()), zap.Error(err))
	}
	return row.ID, authn.Principal{
		UserID:     row.UserID,
		Audience:   authn.AudienceAdmin,
		AMR:        []string{"api_token"},
		ExpiresAt:  row.ExpiresAt,
		TokenScope: row.Scope,
	}, nil
}

func toAPIToken(r model.APIToken) APIToken {
	return APIToken{
		ID: r.ID, UserID: r.UserID, Name: r.Name, Scope: r.Scope, Tail: r.TokenTail,
		CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, LastUsedAt: r.LastUsedAt, RevokedAt: r.RevokedAt,
	}
}

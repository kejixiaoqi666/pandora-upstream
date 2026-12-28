package handler

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/module/auth/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// APITokens 是 AI 运维令牌的后台接口要的 service 方法；*service.Service 实现它。
type APITokens interface {
	CreateAPIToken(ctx context.Context, in service.CreateAPITokenInput) (service.APIToken, string, error)
	APITokens(ctx context.Context) ([]service.APIToken, error)
	RevokeAPIToken(ctx context.Context, id uuid.UUID) error
}

var _ APITokens = (*service.Service)(nil)

type createAPITokenRequest struct {
	Name  string `json:"name"`
	Scope string `json:"scope"`
	Days  int    `json:"days"`
}

type apiTokenDTO struct {
	ID         string     `json:"id"`
	UserID     string     `json:"user_id"`
	OwnerEmail string     `json:"owner_email"`
	Name       string     `json:"name"`
	Scope      string     `json:"scope"`
	Tail       string     `json:"tail"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

type apiTokenListResponse struct {
	Tokens  []apiTokenDTO `json:"tokens"`
	MaxLive int           `json:"max_live"`
	MaxDays int           `json:"max_days"`
}

type createAPITokenResponse struct {
	Token apiTokenDTO `json:"token"`
	// Secret 是令牌明文，只在这一次响应里出现
	Secret string `json:"secret"`
}

func toAPITokenDTO(t service.APIToken) apiTokenDTO {
	utc := func(p *time.Time) *time.Time {
		if p == nil {
			return nil
		}
		v := p.UTC()
		return &v
	}
	return apiTokenDTO{
		ID: t.ID.String(), UserID: t.UserID.String(), OwnerEmail: t.OwnerEmail, Name: t.Name, Scope: t.Scope, Tail: t.Tail,
		CreatedAt: t.CreatedAt.UTC(), ExpiresAt: t.ExpiresAt.UTC(), LastUsedAt: utc(t.LastUsedAt), RevokedAt: utc(t.RevokedAt),
	}
}

// listAPITokens 是 GET /v1/api-tokens。
func (h *Handler) listAPITokens(c *gin.Context) {
	rows, err := h.tokens.APITokens(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := apiTokenListResponse{Tokens: make([]apiTokenDTO, len(rows)), MaxLive: service.APITokenMaxLive, MaxDays: service.APITokenMaxDays}
	for i, r := range rows {
		out.Tokens[i] = toAPITokenDTO(r)
	}
	httpx.OK(c, out)
}

// createAPIToken 是 POST /v1/api-tokens：回这一行与只出现一次的明文。
func (h *Handler) createAPIToken(c *gin.Context) {
	var req createAPITokenRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	t, secret, err := h.tokens.CreateAPIToken(c.Request.Context(),
		service.CreateAPITokenInput{Name: req.Name, Scope: req.Scope, Days: req.Days})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, createAPITokenResponse{Token: toAPITokenDTO(t), Secret: secret})
}

// revokeAPIToken 是 DELETE /v1/api-tokens/:id。
func (h *Handler) revokeAPIToken(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.Newf(errs.NotFound, "令牌不存在或已吊销"))
		return
	}
	if err := h.tokens.RevokeAPIToken(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

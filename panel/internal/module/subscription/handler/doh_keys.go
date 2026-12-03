package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// DoHKeyService 是站点级 DoH 密钥管理用到的 service 方法。
type DoHKeyService interface {
	AdminDoHKeys(ctx context.Context) ([]service.DoHKey, error)
	AdminCreateDoHKey(ctx context.Context, label, note string, limit int) (service.DoHKeyCreated, error)
	AdminUpdateDoHKey(ctx context.Context, id uuid.UUID, note string, limit int) (service.DoHKey, error)
	AdminRevokeDoHKey(ctx context.Context, id uuid.UUID, reason string) error
}

type dohKeyItem struct {
	ID           uuid.UUID  `json:"id"`
	Label        string     `json:"label"`
	Hint         string     `json:"hint"`
	LimitPerHour int        `json:"limit_per_hour"`
	Active       bool       `json:"active"`
	Note         string     `json:"note"`
	CreatedAt    time.Time  `json:"created_at"`
	RevokedAt    *time.Time `json:"revoked_at"`
	LastUsedAt   *time.Time `json:"last_used_at"`
}

type dohKeyListResponse struct {
	Items []dohKeyItem `json:"items"`
	Limit struct {
		Default int `json:"default"`
		Max     int `json:"max"`
	} `json:"limit"`
}

type dohKeyCreatedResponse struct {
	Key     dohKeyItem `json:"key"`
	Token   string     `json:"token"`
	URL     string     `json:"url"`
	Backups []string   `json:"backups"`
}

type createDoHKeyRequest struct {
	Label        string `json:"label"`
	Note         string `json:"note"`
	LimitPerHour int    `json:"limit_per_hour"`
}

type updateDoHKeyRequest struct {
	Note         string `json:"note"`
	LimitPerHour int    `json:"limit_per_hour"`
}

type revokeDoHKeyRequest struct {
	Reason string `json:"reason"`
}

func toDoHKeyItem(k service.DoHKey) dohKeyItem {
	return dohKeyItem{
		ID: k.ID, Label: k.Label, Hint: k.Hint, LimitPerHour: k.LimitPerHour, Active: k.Active, Note: k.Note,
		CreatedAt: utc(k.CreatedAt), RevokedAt: utcPtr(k.RevokedAt), LastUsedAt: utcPtr(k.LastUsedAt),
	}
}

func parseKeyID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.Newf(errs.NotFound, "密钥不存在"))
		return uuid.Nil, false
	}
	return id, true
}

// adminDoHKeys 是后台列出站点级 DoH 密钥 GET /v1/doh-keys。
func (h *Handler) adminDoHKeys(c *gin.Context) {
	keys, err := h.svc.AdminDoHKeys(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	resp := dohKeyListResponse{Items: make([]dohKeyItem, 0, len(keys))}
	for _, k := range keys {
		resp.Items = append(resp.Items, toDoHKeyItem(k))
	}
	resp.Limit.Default, resp.Limit.Max = service.DefaultDoHKeyLimitPerHour, service.DoHKeyLimitMax
	httpx.OK(c, resp)
}

// adminCreateDoHKey 是后台新建密钥 POST /v1/doh-keys：明文令牌与链接只在这次响应里出现。
func (h *Handler) adminCreateDoHKey(c *gin.Context) {
	var req createDoHKeyRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.AdminCreateDoHKey(c.Request.Context(), req.Label, req.Note, req.LimitPerHour)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	backups := res.Backups
	if backups == nil {
		backups = []string{}
	}
	httpx.Created(c, dohKeyCreatedResponse{Key: toDoHKeyItem(res.Key), Token: res.Token, URL: res.URL, Backups: backups})
}

// adminUpdateDoHKey 是后台改密钥限额与备注 PATCH /v1/doh-keys/:id。
func (h *Handler) adminUpdateDoHKey(c *gin.Context) {
	id, ok := parseKeyID(c)
	if !ok {
		return
	}
	var req updateDoHKeyRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	k, err := h.svc.AdminUpdateDoHKey(c.Request.Context(), id, req.Note, req.LimitPerHour)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toDoHKeyItem(k))
}

// adminRevokeDoHKey 是后台吊销密钥 POST /v1/doh-keys/:id/revoke（立即生效；原因选填，没有请求体按空处理）。
func (h *Handler) adminRevokeDoHKey(c *gin.Context) {
	id, ok := parseKeyID(c)
	if !ok {
		return
	}
	var req revokeDoHKeyRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := h.svc.AdminRevokeDoHKey(c.Request.Context(), id, req.Reason); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

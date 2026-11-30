package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type admPurgePreviewResponse struct {
	Email    string           `json:"email"`
	Status   string           `json:"status"`
	Counts   map[string]int64 `json:"counts"`
	Blockers []string         `json:"blockers"`
}

type admPurgeRequest struct {
	Reason string `json:"reason" binding:"max=1000"`
}

type admPurgeResponse struct {
	OK      bool             `json:"ok"`
	ShortID string           `json:"short_id"`
	Counts  map[string]int64 `json:"counts"`
}

// purgePreview 对应 GET /v1/users/:id/purge-preview
func (h *Handler) purgePreview(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	info, err := h.svc.PurgePreview(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, admPurgePreviewResponse{Email: info.Email, Status: info.Status, Counts: info.Counts, Blockers: info.Blockers})
}

// purgeUser 对应 POST /v1/users/:id/purge
func (h *Handler) purgeUser(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req admPurgeRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.PurgeUser(c.Request.Context(), id, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, admPurgeResponse{OK: true, ShortID: res.ShortID, Counts: res.Counts})
}

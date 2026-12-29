package handler

import (
	"encoding/json"
	"strings"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type admSetEmailRequest struct {
	Email  string `json:"email" binding:"required,max=320"`
	Reason string `json:"reason" binding:"max=1000"`
}

type admCreateUserRequest struct {
	Email    string `json:"email" binding:"required,max=320"`
	Password string `json:"password" binding:"required,max=1024"`
	GroupID  string `json:"group_id" binding:"max=64"`
}

type admCreateUserResponse struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
}

type admSetNoteRequest struct {
	DisplayName *string `json:"display_name" binding:"omitempty,max=400"`
	AdminNote   *string `json:"admin_note" binding:"omitempty,max=8000"`
}

type admDeleteUserRequest struct {
	Reason string `json:"reason" binding:"max=1000"`
}

// admBulkBanRequest 的 filter 与批量预览相同。
type admBulkBanRequest struct {
	Filter        json.RawMessage `json:"filter"`
	ExpectedTotal int64           `json:"expected_total" binding:"min=0"`
	Reason        string          `json:"reason" binding:"max=1000"`
}

type admSetEmailResponse struct {
	OK    bool   `json:"ok"`
	Email string `json:"email"`
}

type admDeleteUserResponse struct {
	OK                      bool   `json:"ok"`
	ShortID                 string `json:"short_id"`
	TerminatedSubscriptions int    `json:"terminated_subscriptions"`
}

type admBulkBanResponse struct {
	Banned  int            `json:"banned"`
	Skipped map[string]int `json:"skipped"`
}

// setUserEmail 对应 POST /v1/users/:id/email
func (h *Handler) setUserEmail(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req admSetEmailRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.AdminSetEmail(c.Request.Context(), id, req.Email, req.Reason); err != nil {
		httpx.Fail(c, err)
		return
	}
	normalized := strings.ToLower(strings.TrimSpace(req.Email))
	httpx.OK(c, admSetEmailResponse{OK: true, Email: normalized})
}

// createUser 对应 POST /v1/users：后台新建一个指定邮箱的用户，回 201 与 id（不回口令）。
func (h *Handler) createUser(c *gin.Context) {
	var req admCreateUserRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in := service.AdminCreateUserInput{Email: req.Email, Password: req.Password}
	if req.GroupID != "" {
		gid, err := uuid.Parse(req.GroupID)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"group_id": "分组标识格式不正确"}))
			return
		}
		in.GroupID = &gid
	}
	u, err := h.svc.AdminCreateUser(c.Request.Context(), in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, admCreateUserResponse{ID: u.ID, Email: u.Email})
}

// setUserNote 对应 POST /v1/users/:id/note
func (h *Handler) setUserNote(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req admSetNoteRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.AdminSetNote(c.Request.Context(), id, req.DisplayName, req.AdminNote); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, admOKResponse{OK: true})
}

// deleteUser 对应 POST /v1/users/:id/delete
func (h *Handler) deleteUser(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req admDeleteUserRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.DeleteUser(c.Request.Context(), id, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, admDeleteUserResponse{
		OK:                      true,
		ShortID:                 res.ShortID,
		TerminatedSubscriptions: res.TerminatedSubscriptions,
	})
}

// bulkBan 对应 POST /v1/users/bulk/ban
func (h *Handler) bulkBan(c *gin.Context) {
	var req admBulkBanRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	f, err := service.ParseUserFilter(req.Filter)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.BulkBan(c.Request.Context(), f, req.ExpectedTotal, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	skipped := res.Skipped
	if skipped == nil {
		skipped = map[string]int{}
	}
	httpx.OK(c, admBulkBanResponse{Banned: res.Banned, Skipped: skipped})
}

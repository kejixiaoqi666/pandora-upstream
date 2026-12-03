package handler

import (
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type admInviteeResponse struct {
	ID          string    `json:"id"`
	Email       string    `json:"email"`
	DisplayName *string   `json:"display_name"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	BoundAt     time.Time `json:"bound_at"`
}

type admInviteesResponse struct {
	Invitees []admInviteeResponse `json:"invitees"`
	Total    int64                `json:"total"`
}

// userInvitees 是后台用户详情「邀请与佣金」里的下线名单，绑定时间新的在前。
func (h *Handler) userInvitees(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	limit, offset, err := pagination.Parse(c, 20, 100)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.svc.UserInvitees(c.Request.Context(), id, limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]admInviteeResponse, len(rows))
	for i, r := range rows {
		out[i] = admInviteeResponse{ID: r.ID.String(), Email: r.Email, DisplayName: r.DisplayName, Status: r.Status, CreatedAt: r.CreatedAt, BoundAt: r.BoundAt}
	}
	httpx.OK(c, admInviteesResponse{Invitees: out, Total: total})
}

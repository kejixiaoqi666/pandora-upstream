package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// InsiderAccountService 是内鬼组用到的 service 方法。
type InsiderAccountService interface {
	AddInsiderAccount(ctx context.Context, userID uuid.UUID, reason string) (bool, error)
	ListInsiderAccounts(ctx context.Context) ([]service.InsiderAccount, error)
	RemoveInsiderAccount(ctx context.Context, userID uuid.UUID, reason string) (bool, error)
}

// 内鬼组：入组会换掉该账号全部订阅的节点身份，入组、移出都改变下发内容，所以都挂幂等；读只要登录。
func (h *Handler) registerInsiderAccounts(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/guard/insider-accounts", k.RequireAuth, h.listInsiderAccounts)
	v1.POST("/guard/insider-accounts", k.RequireAuth, k.Idempotency("guard_insider_account_add"), h.addInsiderAccount)
	v1.POST("/guard/insider-accounts/:id/remove", k.RequireAuth, k.Idempotency("guard_insider_account_remove"), h.removeInsiderAccount)
}

type insiderAccountDTO struct {
	UserID    uuid.UUID `json:"user_id"`
	Email     string    `json:"email"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

type insiderAccountsResponse struct {
	Accounts []insiderAccountDTO `json:"accounts"`
}

func (h *Handler) listInsiderAccounts(c *gin.Context) {
	rows, err := h.svc.ListInsiderAccounts(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := insiderAccountsResponse{Accounts: make([]insiderAccountDTO, 0, len(rows))}
	for _, r := range rows {
		out.Accounts = append(out.Accounts, insiderAccountDTO(r))
	}
	httpx.OK(c, out)
}

type addInsiderAccountRequest struct {
	UserID uuid.UUID `json:"user_id"`
	Reason string    `json:"reason"`
}

type addInsiderAccountResponse struct {
	Added bool `json:"added"`
}

func (h *Handler) addInsiderAccount(c *gin.Context) {
	var req addInsiderAccountRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	added, err := h.svc.AddInsiderAccount(c.Request.Context(), req.UserID, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, addInsiderAccountResponse{Added: added})
}

type removeInsiderAccountRequest struct {
	Reason string `json:"reason"`
}

type removeInsiderAccountResponse struct {
	Removed bool `json:"removed"`
}

// removeInsiderAccount 移出内鬼组；removed 为假表示本来就不在组里。请求体可省（原因选填）。
func (h *Handler) removeInsiderAccount(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req removeInsiderAccountRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	removed, err := h.svc.RemoveInsiderAccount(c.Request.Context(), id, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, removeInsiderAccountResponse{Removed: removed})
}

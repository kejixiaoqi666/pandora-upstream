package handler

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type topIPDTO struct {
	IP   string    `json:"ip"`
	Geo  string    `json:"geo"`
	Hits int64     `json:"hits"`
	Last time.Time `json:"last"`
}

type topAccountDTO struct {
	UserID uuid.UUID `json:"user_id"`
	Email  string    `json:"email"`
	Hits   int64     `json:"hits"`
	Last   time.Time `json:"last"`
	Tokens int       `json:"tokens"`
}

type topHitsDTO struct {
	Hours            int             `json:"hours"`
	IPs              []topIPDTO      `json:"ips"`
	Accounts         []topAccountDTO `json:"accounts"`
	UnknownTokenHits int64           `json:"unknown_token_hits"`
}

// topHits 是安全中心首页「被拦最多」的两张排行（GET /v1/guard/top?hours=24）。
func (h *Handler) topHits(c *gin.Context) {
	hours := 24
	if raw := c.Query("hours"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"hours": "格式不正确"}))
			return
		}
		hours = v
	}
	t, err := h.svc.TopHits(c.Request.Context(), hours)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := topHitsDTO{Hours: t.Hours, IPs: make([]topIPDTO, 0, len(t.IPs)), Accounts: make([]topAccountDTO, 0, len(t.Accounts)), UnknownTokenHits: t.UnknownTokenHits}
	for _, r := range t.IPs {
		out.IPs = append(out.IPs, topIPDTO(r))
	}
	for _, a := range t.Accounts {
		out.Accounts = append(out.Accounts, topAccountDTO(a))
	}
	httpx.OK(c, out)
}

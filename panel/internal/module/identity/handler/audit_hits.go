package handler

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type auditHitResponse struct {
	Day  string `json:"day"`
	Name string `json:"name"`
	Hits int64  `json:"hits"`
}

type auditHitsResponse struct {
	Days  int                `json:"days"`
	Items []auditHitResponse `json:"items"`
}

// auditHits 对应 GET /v1/users/:id/audit-hits?days=7：账号最近 N 天每天每个审计名的命中次数。
func (h *Handler) auditHits(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	days := 7
	if raw := c.Query("days"); raw != "" {
		if days, err = strconv.Atoi(raw); err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"days": "格式不正确"}))
			return
		}
	}
	rows, err := h.svc.UserAuditHits(c.Request.Context(), id, days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := auditHitsResponse{Days: days, Items: make([]auditHitResponse, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, auditHitResponse{Day: r.Day.UTC().Format(time.DateOnly), Name: r.Name, Hits: r.Hits})
	}
	httpx.OK(c, out)
}

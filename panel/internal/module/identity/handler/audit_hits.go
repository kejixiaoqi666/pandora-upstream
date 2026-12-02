package handler

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// auditHitsDTO 是用户审计命中的响应。
type auditHitsDTO struct {
	Days  int           `json:"days"`
	Items []auditHitDTO `json:"items"`
}

type auditHitDTO struct {
	Day  string `json:"day"`
	Name string `json:"name"`
	Hits int64  `json:"hits"`
}

// auditHits 对应 GET /v1/users/:id/audit-hits?days=N：账号最近 N 天（缺省 7）每天每个审计名的命中次数。
func (h *Handler) auditHits(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	days := 7
	if v := c.Query("days"); v != "" {
		if days, err = strconv.Atoi(v); err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"days": "天数应为整数"}))
			return
		}
	}
	rows, err := h.svc.UserAuditHits(c.Request.Context(), id, days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]auditHitDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, auditHitDTO{Day: r.Day.UTC().Format(time.DateOnly), Name: r.Name, Hits: r.Hits})
	}
	httpx.OK(c, auditHitsDTO{Days: days, Items: out})
}

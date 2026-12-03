package handler

import (
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type auditSubDTO struct {
	SubscriptionID uuid.UUID `json:"subscription_id"`
	Label          string    `json:"label"`
	UserID         uuid.UUID `json:"user_id"`
	Email          string    `json:"email"`
	Hits           int64     `json:"hits"`
}

type auditRuleDTO struct {
	Name string        `json:"name"`
	Hits int64         `json:"hits"`
	Subs int64         `json:"subs"`
	Top  []auditSubDTO `json:"top"`
}

type auditRulesDTO struct {
	Days  int            `json:"days"`
	Rules []auditRuleDTO `json:"rules"`
}

// auditRules 是安全中心「日志 › 规则审计」（GET /v1/guard/audit-rules?days=7）：最近 N 天每个审计名的命中汇总。
func (h *Handler) auditRules(c *gin.Context) {
	days := 7
	if raw := c.Query("days"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"days": "格式不正确"}))
			return
		}
		days = v
	}
	rules, err := h.svc.AuditRules(c.Request.Context(), days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := auditRulesDTO{Days: days, Rules: make([]auditRuleDTO, 0, len(rules))}
	for _, r := range rules {
		top := make([]auditSubDTO, 0, len(r.Top))
		for _, t := range r.Top {
			top = append(top, auditSubDTO(t))
		}
		out.Rules = append(out.Rules, auditRuleDTO{Name: r.Name, Hits: r.Hits, Subs: r.Subs, Top: top})
	}
	httpx.OK(c, out)
}

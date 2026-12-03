package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type quotaLimitRequest struct {
	Metric     string `json:"metric"`
	Period     string `json:"period"`
	LimitBytes *int64 `json:"limit_bytes"`
	Reason     string `json:"reason"`
}

// quotaLimitResponse 是改订阅配额上限的响应。
type quotaLimitResponse struct {
	OK bool `json:"ok"`
}

// adminSetQuotaLimit 改一份订阅某个配额行的上限。
func (h *Handler) adminSetQuotaLimit(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	var req quotaLimitRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.AdminSetQuotaLimit(c.Request.Context(), id, req.Metric, req.Period, req.LimitBytes, req.Reason); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, quotaLimitResponse{OK: true})
}

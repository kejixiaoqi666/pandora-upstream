package handler

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

type importDayResponse struct {
	Date   string           `json:"date"`
	Views  map[string]int64 `json:"views"`
	Copies int64            `json:"copies"`
	Opens  map[string]int64 `json:"opens"`
}

type importStatsResponse struct {
	Days    []importDayResponse `json:"days"`
	Devices []string            `json:"devices"`
	Apps    []string            `json:"apps"`
}

// adminImportStats 是后台导入页统计 GET /v1/subscription-import-stats?days=7（最多 30 天，日期按站点时区）。
func (h *Handler) adminImportStats(c *gin.Context) {
	days := 7
	if raw := c.Query("days"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 30 {
			httpx.Fail(c, errs.Invalid(map[string]string{"days": "填 1 到 30"}))
			return
		}
		days = v
	}
	rows, err := h.svc.ImportStats(c.Request.Context(), days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := importStatsResponse{Days: make([]importDayResponse, 0, len(rows)), Devices: service.ImportDevices, Apps: service.ImportApps}
	for _, r := range rows {
		out.Days = append(out.Days, importDayResponse{Date: r.Date, Views: r.Views, Copies: r.Copies, Opens: r.Opens})
	}
	httpx.OK(c, out)
}

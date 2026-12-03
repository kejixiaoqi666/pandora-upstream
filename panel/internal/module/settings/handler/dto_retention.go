package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// retentionItemResponse 是一项保留期：当前值与上下限、缺省、它管的表（后台按表名去系统状态的占用里取大小）。
type retentionItemResponse struct {
	Field   string   `json:"field"`
	Days    int      `json:"days"`
	Default int      `json:"default"`
	Min     int      `json:"min"`
	Max     int      `json:"max"`
	Tables  []string `json:"tables"`
}

type retentionResponse struct {
	Items            []retentionItemResponse `json:"items"`
	WeeklyFullBackup bool                    `json:"weekly_full_backup"`
}

// setRetentionRequest 整份写：每一项都必填（缺一项回 422 fields.<字段>）。
type setRetentionRequest struct {
	Days             map[string]int `json:"days"`
	WeeklyFullBackup *bool          `json:"weekly_full_backup"`
}

func toRetentionResponse(r service.Retention) retentionResponse {
	items := make([]retentionItemResponse, 0, len(service.RetentionItems))
	for _, it := range service.RetentionItems {
		tables := it.Tables
		if tables == nil {
			tables = []string{}
		}
		items = append(items, retentionItemResponse{
			Field: it.Field, Days: r.Get(it.Field), Default: it.Default, Min: it.Min, Max: it.Max, Tables: tables,
		})
	}
	return retentionResponse{Items: items, WeeklyFullBackup: r.WeeklyFullBackup}
}

func (h *Handler) getRetention(c *gin.Context) {
	r, err := h.svc.Retention(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toRetentionResponse(r))
}

func (h *Handler) setRetention(c *gin.Context) {
	ctx := c.Request.Context()
	var req setRetentionRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	fields := map[string]string{}
	known := make(map[string]bool, len(service.RetentionItems))
	for _, it := range service.RetentionItems {
		known[it.Field] = true
	}
	for k := range req.Days {
		if !known[k] {
			fields["days."+k] = "没有这一项"
		}
	}
	if req.WeeklyFullBackup == nil {
		fields["weekly_full_backup"] = "必填"
	}
	if len(fields) > 0 {
		httpx.Fail(c, errs.Invalid(fields))
		return
	}
	v := service.Retention{Days: req.Days, WeeklyFullBackup: *req.WeeklyFullBackup}
	if v.Days == nil {
		v.Days = map[string]int{}
	}
	if err := h.svc.SetRetention(ctx, v); err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := h.svc.Retention(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toRetentionResponse(r))
}

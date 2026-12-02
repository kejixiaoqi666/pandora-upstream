package handler

import (
	"encoding/csv"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// accessExport 按访问日志的筛选导出 CSV（最多 service.AccessExportMax 行，写审计 security.access_exported）。
func (h *Handler) accessExport(c *gin.Context) {
	var q accessLogQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		httpx.Fail(c, err)
		return
	}
	items, err := h.svc.ExportAccessLog(c.Request.Context(), q.toQuery(0, 0))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	writeCSVHead(c, "access-log.csv")
	cw := csv.NewWriter(c.Writer)
	_ = cw.Write([]string{"时间（UTC）", "分类", "动作", "结果", "来源 IP", "归属地", "网络类型", "账号", "账号 ID", "被试账号", "客户端"})
	for _, it := range items {
		uid := ""
		if it.UserID != nil {
			uid = it.UserID.String()
		}
		_ = cw.Write([]string{
			it.At.UTC().Format("2006-01-02 15:04:05"),
			it.Category,
			it.Action,
			it.Outcome,
			it.IP,
			service.CSVCell(it.Geo),
			it.NetworkKind,
			service.CSVCell(it.UserEmail),
			uid,
			service.CSVCell(it.TargetUserEmail),
			service.CSVCell(it.UserAgent),
		})
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		plog.From(c.Request.Context()).Error("access log export csv flush", zap.Error(err))
	}
}

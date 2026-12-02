package service

import (
	"context"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
)

// 访问日志导出（2026-11-10 第 3 批，对照订阅网关的日志导出）：与列表同一套筛选，按页取到上限为止，
// 交出之前写一条审计（导出带明文来源 IP，事后要查得到谁导过什么）；审计写不进去就不交出。

const (
	// AccessExportMax 是一次导出的最多行数
	AccessExportMax  = 5000
	accessExportPage = 200
	// ActionAccessExported 是导出访问日志的审计动作
	ActionAccessExported = "security.access_exported"
)

// ExportAccessLog 按 q 的筛选导出访问日志（新的在前，最多 AccessExportMax 行）；q 的 Limit、Offset 不用。
func (s *Service) ExportAccessLog(ctx context.Context, q AccessLogQuery) ([]AccessItem, error) {
	if _, err := principal(ctx); err != nil {
		return nil, err
	}
	out := make([]AccessItem, 0, accessExportPage)
	for offset := 0; offset < AccessExportMax; offset += accessExportPage {
		page := q
		page.Limit, page.Offset = accessExportPage, offset
		items, err := s.AccessLog(ctx, page)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if len(items) < accessExportPage {
			break
		}
	}
	if len(out) > AccessExportMax {
		out = out[:AccessExportMax]
	}
	filter := map[string]any{}
	for k, v := range map[string]string{"category": q.Category, "outcome": q.Outcome, "ip": q.IP, "user": q.User} {
		if v != "" {
			filter[k] = v
		}
	}
	if err := s.writeAudit(ctx, auditsvc.Event{Action: ActionAccessExported, ResourceType: "access_log", Data: map[string]any{
		"filter": filter, "rows": len(out),
	}}); err != nil {
		return nil, err
	}
	return out, nil
}

package service

import (
	"context"
	"fmt"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// WindowRetentionDays 是窗口登记的保留期：登记只为幂等去重，没有页面读它（待拍板第 5 项定 7 天，原 35 天）。
// 接收端按同一个数拒收更旧的窗口（service.go 的 maxAge）：更旧的重发已无法去重。
// 日汇总、打包、中转、缺口与网站汇总按后台「数据保留」的 access_days（缺省 90 天）。
// 分流规则审计的两张表按固定保留期（AuditReportRetentionDays、AuditDailyRetentionDays，audit.go），走库函数清理（00208）。
const WindowRetentionDays = 7

// UseRetention 接上数据保留设置（启动装配时调用，不并发安全）。
func (s *Service) UseRetention(src settingssvc.RetentionSource) { s.retention = src }

// RetentionTables 是保留期清理的表名，定时任务按这个顺序逐表清。
var RetentionTables = []string{"access_windows", "access_daily", "access_packed_daily", "access_relay_daily", "access_gaps", "access_site_daily", "audit_reports", "audit_daily"}

// PurgeRetention 删 table 里过了保留期的一批（最多 batch 行），返回删除行数；table 不在 RetentionTables 里返回错误。
func (s *Service) PurgeRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error) {
	switch table {
	case "access_windows":
		return s.repo.PurgeWindows(ctx, now.AddDate(0, 0, -WindowRetentionDays), batch)
	case "audit_reports":
		return s.repo.PurgeAuditReports(ctx, now.AddDate(0, 0, -AuditReportRetentionDays), batch)
	case "audit_daily":
		return s.repo.PurgeAuditDaily(ctx, now.AddDate(0, 0, -AuditDailyRetentionDays), batch)
	}
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		return 0, err
	}
	before := now.AddDate(0, 0, -r.Get(settingssvc.RetentionAccess))
	switch table {
	case "access_daily":
		return s.repo.PurgeDaily(ctx, before, batch)
	case "access_packed_daily":
		return s.repo.PurgePacked(ctx, before, batch)
	case "access_relay_daily":
		return s.repo.PurgeRelay(ctx, before, batch)
	case "access_gaps":
		return s.repo.PurgeGaps(ctx, before, batch)
	case "access_site_daily":
		return s.repo.PurgeSites(ctx, before, batch)
	default:
		return 0, fmt.Errorf("未知的保留期清理表: %s", table)
	}
}

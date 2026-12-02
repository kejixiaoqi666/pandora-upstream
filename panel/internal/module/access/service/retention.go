package service

import (
	"context"
	"fmt"
	"time"
)

// 保留期（docs/pdnd-access-log.md，用户 11-04 定）：窗口登记只为幂等去重，35 天（须不短于节点本地的 30 天，
// 也与 maxAge 一致：更旧的重发会被拒收）；日汇总与缺口说明 90 天。
const (
	WindowRetentionDays = 35
	DailyRetentionDays  = 90
	GapRetentionDays    = 90
)

// RetentionTables 是保留期清理的表名，定时任务按这个顺序逐表清。
var RetentionTables = []string{"access_windows", "access_daily", "access_packed_daily", "access_relay_daily", "access_gaps", "audit_reports", "audit_daily"}

// PurgeRetention 删 table 里过了保留期的一批（最多 batch 行），返回删除行数；table 不在 RetentionTables 里返回错误。
func (s *Service) PurgeRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error) {
	switch table {
	case "access_windows":
		return s.repo.PurgeWindows(ctx, now.AddDate(0, 0, -WindowRetentionDays), batch)
	case "access_daily":
		return s.repo.PurgeDaily(ctx, now.AddDate(0, 0, -DailyRetentionDays), batch)
	case "access_packed_daily":
		return s.repo.PurgePacked(ctx, now.AddDate(0, 0, -DailyRetentionDays), batch)
	case "access_relay_daily":
		return s.repo.PurgeRelay(ctx, now.AddDate(0, 0, -DailyRetentionDays), batch)
	case "access_gaps":
		return s.repo.PurgeGaps(ctx, now.AddDate(0, 0, -GapRetentionDays), batch)
	case "audit_reports":
		return s.repo.PurgeAuditReports(ctx, now.AddDate(0, 0, -AuditReportRetentionDays), batch)
	case "audit_daily":
		return s.repo.PurgeAuditDaily(ctx, now.AddDate(0, 0, -AuditDailyRetentionDays), batch)
	default:
		return 0, fmt.Errorf("未知的保留期清理表: %s", table)
	}
}

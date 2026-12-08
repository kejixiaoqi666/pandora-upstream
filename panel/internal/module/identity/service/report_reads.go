package service

import (
	"context"
	"time"
)

// ReportUserCounts 是看板的用户计数。
type ReportUserCounts struct {
	Total         int64 // 全部用户
	Active        int64 // status = active
	CreatedSince  int64 // created_at >= since（站点时区今天零点）
	CreatedRecent int64 // created_at >= recentSince（现在 − 7 天）
}

// ReportUserCounts 一条 SQL 数出看板的用户计数。
func (s *Service) ReportUserCounts(ctx context.Context, since, recentSince time.Time) (ReportUserCounts, error) {
	row, err := s.repo.ReportUserCounts(ctx, since, recentSince)
	if err != nil {
		return ReportUserCounts{}, err
	}
	return ReportUserCounts{
		Total:         row.Total,
		Active:        row.Active,
		CreatedSince:  row.CreatedSince,
		CreatedRecent: row.CreatedRecent,
	}, nil
}

// SignupWindows 给系统状态的「业务指标」：days+1 个等长时段里新建的账号数，第 k 个是 (end − k 天 − window, end − k 天]；
// [0] 是最近一段，其余是前几天同一时段，拿来比「今天这个钟点比平常少了多少」，不受白天夜里的起伏影响。
func (s *Service) SignupWindows(ctx context.Context, end time.Time, window time.Duration, days int) ([]int64, error) {
	return s.repo.SignupWindows(ctx, end, window, days)
}

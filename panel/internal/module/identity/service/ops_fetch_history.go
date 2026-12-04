package service

// 用户详情「订阅记录」：一个账号经他的订阅链接拉取订阅的完整历史（风控页签只放最近 50 次）。
// 只给管理员；来源 IP 与风控页签的「最近订阅拉取」同一口径（明文下发，前端默认打码）。

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// userFetchMaxDays 是一次查询最多跨几天（含两端），防止一页查询扫整张拉取日志。
const userFetchMaxDays = 366

// UserSubFetches 读一个账号在日期范围内的订阅拉取记录（按拉取时间倒序翻页）。
func (s *Service) UserSubFetches(ctx context.Context, userID uuid.UUID, q UserFetchQuery) (UserFetchPage, error) {
	if _, err := principal(ctx); err != nil {
		return UserFetchPage{}, err
	}
	subs, err := s.needSubs()
	if err != nil {
		return UserFetchPage{}, err
	}
	if _, ok, err := s.repo.UserByID(ctx, userID); err != nil {
		return UserFetchPage{}, err
	} else if !ok {
		return UserFetchPage{}, errs.New(errs.NotFound)
	}
	from, to := q.From.UTC().Truncate(24*time.Hour), q.To.UTC().Truncate(24*time.Hour)
	if q.To.IsZero() {
		to = s.now().UTC().Truncate(24 * time.Hour)
	}
	if q.From.IsZero() {
		from = to.AddDate(0, 0, -29)
	}
	if from.After(to) {
		return UserFetchPage{}, errs.Invalid(map[string]string{"from": "开始日期不能晚于结束日期"})
	}
	if to.Sub(from) >= userFetchMaxDays*24*time.Hour {
		return UserFetchPage{}, errs.Invalid(map[string]string{"from": "一次最多查一年"})
	}
	items, total, err := subs.UserFetchHistory(ctx, userID, from, to.AddDate(0, 0, 1), q.Limit, q.Offset)
	if err != nil {
		return UserFetchPage{}, err
	}
	if items == nil {
		items = []FetchRecord{}
	}
	return UserFetchPage{Items: items, Total: total, From: from, To: to}, nil
}

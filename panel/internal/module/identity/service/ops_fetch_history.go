package service

// 用户详情「订阅记录」：一个账号经他的订阅链接拉取订阅的完整历史（风控页签只放最近 50 次）。
// 与「节点访问」同口径：只给管理员；来源 IP 只给打码串与「显示」令牌，明文走 TraceReveal（那里写查看明文的审计）；
// 每次查询本身也写一条审计（security.sub_fetches_viewed，只记账号、日期范围和返回条数，不记 IP 与客户端），写不进去就不给看。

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
	p, err := principal(ctx)
	if err != nil {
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
	now := s.now().UTC()
	from, to := q.From.UTC().Truncate(24*time.Hour), q.To.UTC().Truncate(24*time.Hour)
	if q.To.IsZero() {
		to = now.Truncate(24 * time.Hour)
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
	recs, total, err := subs.UserFetchHistory(ctx, userID, from, to.AddDate(0, 0, 1), q.Limit, q.Offset)
	if err != nil {
		return UserFetchPage{}, err
	}
	// 先写审计再返回数据：审计写不进去就不给看。
	filter := map[string]any{
		"from": from.Format(time.DateOnly), "to": to.Format(time.DateOnly),
		"limit": q.Limit, "offset": q.Offset, "returned": len(recs), "total": total,
	}
	if err := s.ops.RecordSubFetchView(ctx, userID, filter); err != nil {
		return UserFetchPage{}, err
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return UserFetchPage{}, err
	}
	out := UserFetchPage{Items: make([]UserFetchItem, 0, len(recs)), Total: total, From: from, To: to}
	for _, r := range recs {
		out.Items = append(out.Items, UserFetchItem{
			IPMasked: maskIP(r.IP), Reveal: traceToken(sealer, p.UserID, r.IP, now),
			RequestID: r.RequestID, UserAgent: r.UserAgent, Family: r.Family, Result: r.Result, Format: r.Format,
			At: r.At, Ops: r.Ops, NodeCount: r.NodeCount, Bytes: r.Bytes, TokenPrefix: r.TokenPrefix,
		})
	}
	return out, nil
}

package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// linkSourceWindow 是链接列表里「近期不同来源数」的统计窗口（用户端显示为近 24 小时）。
const linkSourceWindow = 24 * time.Hour

// MyLinks 是用户端「订阅链接」：本人每份续费窗口没关的订阅当前的有效链接（过期 30 天内的也列，Expired 为真、只读），
// 以及窗口已关、只靠独立节点授权服务的（Expired 同样为真），按凭据创建时间倒序；永不为 nil。
func (s *Service) MyLinks(ctx context.Context) ([]Link, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	d, err := s.needDelivery()
	if err != nil {
		return nil, err
	}
	prefix, err := s.pathPrefix(ctx, d)
	if err != nil {
		return nil, err
	}
	guard, err := s.importGuardOf(ctx, d)
	if err != nil {
		return nil, err
	}
	now := s.clock()
	rows, err := s.repo.LinksByUser(ctx, p.UserID, now.Add(-linkSourceWindow), now)
	if err != nil {
		return nil, subErr(err)
	}
	// 窗口已关的候选（还绑着有效授权）按名单口径筛：此刻只靠独立节点服务的才列（第 97 项）。
	// grantOnlyServing 先不带管理员名单查，普通用户不多读管理员名单；没有关窗的候选就不查
	var closed []uuid.UUID
	for _, row := range rows {
		if row.RenewalClosedAt != nil {
			closed = append(closed, row.SubscriptionID)
		}
	}
	serving := map[uuid.UUID]bool{}
	if len(closed) > 0 {
		if serving, err = s.grantOnlyServing(ctx, p.UserID, closed, now); err != nil {
			return nil, err
		}
	}
	base, err := s.linkBase(ctx, d, p.UserID)
	if err != nil {
		return nil, err
	}
	out := make([]Link, 0, len(rows))
	for _, row := range rows {
		if row.RenewalClosedAt != nil && !serving[row.SubscriptionID] {
			continue
		}
		plain, err := s.sealer.Open(row.TokenEncrypted, CredentialAAD(row.SubscriptionID))
		if err != nil {
			plog.From(ctx).Warn("订阅链接解封失败，跳过", zap.String("subscription_id", row.SubscriptionID.String()))
			continue
		}
		imp := guard
		if guard.Guarded() && row.ImportOpenUntil != nil && row.ImportOpenUntil.After(now) {
			imp.OpenUntil = row.ImportOpenUntil
		}
		out = append(out, Link{
			Import:             imp,
			SubscriptionID:     row.SubscriptionID,
			URL:                linkURL(base, prefix, string(plain)),
			FetchCount:         row.FetchCount,
			LastFetchedAt:      row.LastFetchedAt,
			DistinctSources24h: row.DistinctSources,
			Expired:            StateAt(row.Status, row.PeriodEnd, row.RenewalClosedAt, false, now) != StateLive, // LinksByUser 不含分销订阅，没有待激活的
		})
	}
	return out, nil
}

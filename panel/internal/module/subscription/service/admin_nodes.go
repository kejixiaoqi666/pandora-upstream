package service

// 管理员的订阅拿全部在线节点：不看套餐、权限组、用户组，也不因流量用尽被移出节点名单（管理员流量沿用现有统计，不设配额）。
// 名单（node 的 Rosters）与线路（node 的 DeliverableNodes）都按订阅主人是不是管理员分叉：
// 这里只负责把「是管理员」带出去（ServingSubscription.Admin、NodeQuery.Admin），节点放行的口径仍在 node 模块。
// 管理员身份归 auth，经 AdminDirectory 端口取，不直接读 admins 表。

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// UseAdmins 只在启动装配时调用（不并发安全）。
func (s *Service) UseAdmins(a AdminDirectory) { s.admins = a }

// adminIDs 返回管理员名单（没装配时为空）。名单很短（后台账号），一次一条小查询。
func (s *Service) adminIDs(ctx context.Context) ([]uuid.UUID, error) {
	if s.admins == nil {
		return nil, nil
	}
	ids, err := s.admins.AdminIDs(ctx)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, err)
	}
	return ids, nil
}

// isAdmin 报告用户此刻是否在管理员名单里。
func (s *Service) isAdmin(ctx context.Context, userID uuid.UUID) (bool, error) {
	ids, err := s.adminIDs(ctx)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if id == userID {
			return true, nil
		}
	}
	return false, nil
}

// grantOnlyServing 是 userID 名下 ids 这几份订阅里此刻只靠独立节点授权服务的（repo.GrantOnlyServing，与名单同一个条件）。
// 先不带管理员名单查（管理员只在流量用完时有差别）；有查不到的，再看主人是不是管理员，是就带上他重查一次：
// 普通用户的拉取不因此多读一次管理员名单。
func (s *Service) grantOnlyServing(ctx context.Context, userID uuid.UUID, ids []uuid.UUID, now time.Time) (map[uuid.UUID]bool, error) {
	rows, err := s.repo.GrantOnlyServing(ctx, ids, now, nil)
	if err != nil {
		return nil, subErr(err)
	}
	if len(rows) < len(ids) {
		admin, err := s.isAdmin(ctx, userID)
		if err != nil {
			return nil, err
		}
		if admin {
			if rows, err = s.repo.GrantOnlyServing(ctx, ids, now, []uuid.UUID{userID}); err != nil {
				return nil, subErr(err)
			}
		}
	}
	out := make(map[uuid.UUID]bool, len(rows))
	for _, id := range rows {
		out[id] = true
	}
	return out, nil
}

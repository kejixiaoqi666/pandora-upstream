package service

import (
	"context"
	"fmt"
	"sort"

	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// sortCandidateMax 是按别的模块的值排序时最多处理的命中人数：先取全部命中的用户 id，
// 再批量取值、在内存里排。超过它就让管理员先缩小筛选范围，免得一次取几十万人的值。
const sortCandidateMax = 20000

// normalizeSort 校验排序键并补缺省（注册时间、新的在前）。
func normalizeSort(s UserSort) (UserSort, error) {
	switch s.Key {
	case "":
		return UserSort{Key: SortCreated, Desc: true}, nil
	case SortCreated, SortLastLogin, SortExpire, SortBalance, SortInvitees, SortTraffic, SortPaid, SortOnline:
		return s, nil
	}
	return UserSort{}, errs.Invalid(map[string]string{"sort": "排序只能按注册时间、最近登录、到期时间、余额、邀请人数、已用流量、累计付款或在线设备"})
}

// sortsInSQL 报告这个键能不能直接在 users 表上排。
func sortsInSQL(key string) bool { return key == SortCreated || key == SortLastLogin }

// listSorted 是按别的模块的值（到期时间、余额）或聚合值（邀请人数）排序的列表：
// 命中的用户 id 一次取出，批量取排序值，在内存里稳定排序（并列的保持注册时间倒序），再只取这一页的行。
func (s *Service) listSorted(ctx context.Context, q repo.UserListQuery, srt UserSort, limit, offset int) ([]repo.UserListRow, int64, error) {
	ids, err := s.repo.MatchingIDs(ctx, q, sortCandidateMax+1)
	if err != nil {
		return nil, 0, err
	}
	if len(ids) > sortCandidateMax {
		return nil, 0, errs.Invalid(map[string]string{
			"sort": fmt.Sprintf("符合条件的用户超过 %d 位，先缩小筛选范围再按这一项排序", sortCandidateMax),
		})
	}
	total := int64(len(ids))
	if offset >= len(ids) {
		return []repo.UserListRow{}, total, nil
	}
	ordered, err := s.orderIDs(ctx, ids, srt)
	if err != nil {
		return nil, 0, err
	}
	end := min(offset+limit, len(ordered))
	page := ordered[offset:end]

	rows, err := s.repo.ListUsers(ctx, repo.UserListQuery{Sets: []repo.IDSet{{IDs: page}}}, len(page), 0)
	if err != nil {
		return nil, 0, err
	}
	byID := make(map[uuid.UUID]repo.UserListRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	out := make([]repo.UserListRow, 0, len(page))
	for _, id := range page {
		if r, ok := byID[id]; ok {
			out = append(out, r)
		}
	}
	return out, total, nil
}

// sortVal 是一个用户的排序值；ok 为假（没有订阅）的永远排最后，不论升降。
type sortVal struct {
	ok bool
	n  decimal.Decimal
}

// orderIDs 按排序键给 ids 排序；ids 进来时是注册时间倒序，并列的保持这个顺序。
func (s *Service) orderIDs(ctx context.Context, ids []uuid.UUID, srt UserSort) ([]uuid.UUID, error) {
	vals := make(map[uuid.UUID]sortVal, len(ids))
	switch srt.Key {
	case SortBalance:
		wallets, err := s.needWallets()
		if err != nil {
			return nil, err
		}
		bal, err := wallets.UserBalances(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			vals[id] = sortVal{ok: true, n: bal[id]}
		}
	case SortExpire:
		subs, err := s.needSubs()
		if err != nil {
			return nil, err
		}
		cur, err := subs.CurrentSubs(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, c := range cur {
			vals[id] = sortVal{ok: true, n: decimal.NewFromInt(c.PeriodEnd.UnixMicro())}
		}
	case SortTraffic:
		subs, err := s.needSubs()
		if err != nil {
			return nil, err
		}
		used, err := subs.TrafficUsed(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, n := range used {
			vals[id] = sortVal{ok: true, n: decimal.NewFromInt(n)}
		}
	case SortPaid:
		ords, err := s.needOrders()
		if err != nil {
			return nil, err
		}
		stats, err := ords.UserOrderStats(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			vals[id] = sortVal{ok: true, n: stats[id].Paid} // 没有订单按 0，不算「没有值」
		}
	case SortOnline:
		subs, err := s.needSubs()
		if err != nil {
			return nil, err
		}
		online, err := subs.OnlineDevices(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			vals[id] = sortVal{ok: true, n: decimal.NewFromInt(int64(online[id]))} // 没有在线设备按 0，不算「没有值」
		}
	case SortInvitees:
		counts, err := s.repo.InviteeCounts(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			vals[id] = sortVal{ok: true, n: decimal.NewFromInt(counts[id])}
		}
	default:
		return nil, errs.Wrap(errs.Internal, fmt.Errorf("identity: 不支持在内存里按 %q 排序", srt.Key))
	}
	out := append([]uuid.UUID(nil), ids...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := vals[out[i]], vals[out[j]]
		if a.ok != b.ok {
			return a.ok
		}
		if !a.ok {
			return false
		}
		if srt.Desc {
			return a.n.GreaterThan(b.n)
		}
		return a.n.LessThan(b.n)
	})
	return out, nil
}

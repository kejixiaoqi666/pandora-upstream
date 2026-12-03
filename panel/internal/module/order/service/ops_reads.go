package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// UserOrderStat 是一个用户的订单总数与实付合计。
type UserOrderStat struct {
	Orders int64
	Paid   decimal.Decimal
}

// UserOrderStats 批量查询用户的订单聚合统计；空输入返回空 map。
func (s *Service) UserOrderStats(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]UserOrderStat, error) {
	if len(userIDs) == 0 {
		return map[uuid.UUID]UserOrderStat{}, nil
	}
	rows, err := s.repo.UserOrderStatRows(ctx, userIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]UserOrderStat, len(rows))
	for _, r := range rows {
		out[r.UserID] = UserOrderStat{Orders: r.Orders, Paid: r.Paid}
	}
	return out, nil
}

// UserIDsByPaid 按实付合计的闭区间圈用户（后台用户列表的「累计付款」筛选），lo、hi 哪端为 nil 就不限那端。
// 没有已付订单的用户实付是 0：区间含 0 时返回「区间外」的用户并让调用方排除（exclude = true），
// 否则返回「区间内」的用户让调用方只保留；做法同余额区间。
func (s *Service) UserIDsByPaid(ctx context.Context, lo, hi *decimal.Decimal) (ids []uuid.UUID, exclude bool, err error) {
	if lo == nil && hi == nil {
		return []uuid.UUID{}, true, nil // 没有限制：不排除任何人
	}
	zeroIn := (lo == nil || !lo.IsPositive()) && (hi == nil || !hi.IsNegative())
	ids, err = s.repo.UserIDsByPaid(ctx, lo, hi, zeroIn)
	return ids, zeroIn, err
}

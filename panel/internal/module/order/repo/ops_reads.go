package repo

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// UserOrderStatRow 是订单统计聚合 SQL 的行扫描结果。
type UserOrderStatRow struct {
	UserID uuid.UUID       `gorm:"column:user_id"`
	Orders int64           `gorm:"column:orders"`
	Paid   decimal.Decimal `gorm:"column:paid"`
}

// UserOrderStatRows 统计指定用户的订单数与真金白银实付（按用户分组）。
// 实付 = 已付、已履约订单的 payable_amount 之和：渠道支付、线下收款、充值，不含余额抵扣（用户 10-13 定）；
// 用 paid_amount 会把余额抵扣也算进去，充值后再用余额买就重复计，礼品卡、佣金转来的余额也会被当成实付。
func (r *Repo) UserOrderStatRows(ctx context.Context, userIDs []uuid.UUID) ([]UserOrderStatRow, error) {
	if len(userIDs) == 0 {
		return []UserOrderStatRow{}, nil
	}
	lit := uuidArray(userIDs)
	var rows []UserOrderStatRow
	err := r.d.Conn(ctx).Raw(`
		SELECT user_id,
		       count(*) AS orders,
		       coalesce(sum(payable_amount) FILTER (WHERE status IN ('paid','fulfilled')), 0) AS paid
		  FROM orders
		 WHERE user_id = ANY(CAST(? AS uuid[]))
		 GROUP BY user_id`, lit).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if rows == nil {
		return []UserOrderStatRow{}, nil
	}
	return rows, nil
}

func uuidArray(ids []uuid.UUID) string {
	if len(ids) == 0 {
		return "{}"
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(id.String())
	}
	b.WriteByte('}')
	return b.String()
}

// UserIDsByPaid 返回实付合计（口径同 UserOrderStatRows）落在闭区间内（outside 为 false）或区间外（outside 为 true）的用户 id。
// lo、hi 哪个为 nil 就不限那端。没有已付订单的用户不在结果里（调用方按实付 0 处理）。
func (r *Repo) UserIDsByPaid(ctx context.Context, lo, hi *decimal.Decimal, outside bool) ([]uuid.UUID, error) {
	cond := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if lo != nil {
		cond = append(cond, "sum(payable_amount) >= ?")
		args = append(args, *lo)
	}
	if hi != nil {
		cond = append(cond, "sum(payable_amount) <= ?")
		args = append(args, *hi)
	}
	having := ""
	if len(cond) > 0 {
		in := "(" + strings.Join(cond, " AND ") + ")"
		if outside {
			in = "NOT " + in
		}
		having = " HAVING " + in
	}
	var ids []uuid.UUID
	err := r.d.Conn(ctx).Raw(`
		SELECT user_id FROM orders
		 WHERE status IN ('paid','fulfilled')
		 GROUP BY user_id`+having+`
		 ORDER BY user_id`, args...).Scan(&ids).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if ids == nil {
		return []uuid.UUID{}, nil
	}
	return ids, nil
}

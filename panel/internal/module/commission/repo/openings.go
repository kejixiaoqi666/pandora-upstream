package repo

import (
	"context"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// OpeningTotalOf 用户迁入的期初可提现佣金合计（没有为 0）。写入的迁入工具 2026-11-13 已删，表里的存量照旧计入可用佣金。
func (r *Repo) OpeningTotalOf(ctx context.Context, userID uuid.UUID) (decimal.Decimal, error) {
	var total decimal.Decimal
	err := r.d.Conn(ctx).Raw(
		`SELECT COALESCE(sum(amount), 0) FROM commission_openings WHERE user_id = ?`, userID,
	).Scan(&total).Error
	return total, mapErr(err)
}

package service

// 流量重置挂在套餐上（plans.reset_price / reset_limit）：价格空 = 不卖；次数上限空 = 不限，
// 订阅按每周期、一次性按有效期内计（计数在 subscription 按 traffic_reset_logs 算）。
// 订单行快照了金额，所以价格直接可改、不随版本冻结。

import (
	"context"

	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// resetTx 在调用方事务里改流量重置（reset 为 nil = 关掉不卖，价格与次数上限都清空）；输入已校验、套餐已锁，返回推进后的 row_version。
func (s *Service) resetTx(ctx context.Context, cur model.Plan, expected int64, reset *ResetInput) (int64, error) {
	var price *decimal.Decimal
	var limit *int
	if reset != nil {
		p := reset.Price
		price, limit = &p, reset.Limit
	}
	ok, err := s.repo.UpdatePlanReset(ctx, cur.ID, expected, price, limit)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, rowConflict("套餐", expected)
	}
	s.catalogChanged(ctx, rtTablePlans, realtime.OpUpdate, cur.ID)
	return expected + 1, s.writeAudit(ctx, ActionPlanReset, ResourcePlan, cur.ID, map[string]any{
		"before": map[string]any{
			"reset_price": resetPriceAudit(cur.ResetPrice),
			"reset_limit": cur.ResetLimit,
			"row_version": expected,
		},
		"after": map[string]any{
			"reset_price": resetPriceAudit(price),
			"reset_limit": limit,
			"row_version": expected + 1,
		},
	})
}

// resetChanged 判断表单里的流量重置与套餐现值是否不同。
func resetChanged(cur model.Plan, reset *ResetInput) bool {
	if reset == nil {
		return cur.ResetPrice != nil || cur.ResetLimit != nil
	}
	if cur.ResetPrice == nil {
		return true
	}
	return !cur.ResetPrice.Equal(reset.Price) || !samePtr(cur.ResetLimit, reset.Limit)
}

// samePtr 比较两个可空值：都空，或都非空且相等。
func samePtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// resetPriceAudit 把重置价转成审计里的值：nil（不卖）或两位小数的字符串。
func resetPriceAudit(p *decimal.Decimal) any {
	if p == nil {
		return nil
	}
	return p.StringFixed(2)
}

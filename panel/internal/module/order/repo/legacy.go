package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/order/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// LegacyListParams 是历史订单列表的查询条件；零值字段不参与过滤。
type LegacyListParams struct {
	UserID        *uuid.UUID
	Statuses      []string
	Kinds         []string
	TradeNoLike   string      // 非空时与 UserIDs 组成 (trade_no ILIKE 包含 OR user_id IN UserIDs)
	UserIDs       []uuid.UUID // 只在 TradeNoLike 非空时使用
	Limit, Offset int
}

// ListLegacyOrders 分页列历史订单（新的在前）；返回当前页与满足条件的总数。
func (r *Repo) ListLegacyOrders(ctx context.Context, p LegacyListParams) ([]model.LegacyOrder, int64, error) {
	q := r.d.Conn(ctx).Model(&model.LegacyOrder{})
	if p.UserID != nil {
		q = q.Where("user_id = ?", *p.UserID)
	}
	if len(p.Statuses) > 0 {
		q = q.Where("status IN ?", p.Statuses)
	}
	if len(p.Kinds) > 0 {
		q = q.Where("kind IN ?", p.Kinds)
	}
	if p.TradeNoLike != "" {
		pat := db.ContainsPattern(p.TradeNoLike)
		if len(p.UserIDs) > 0 {
			q = q.Where("(trade_no ILIKE ? ESCAPE '\\' OR user_id IN ?)", pat, p.UserIDs)
		} else {
			q = q.Where("trade_no ILIKE ? ESCAPE '\\'", pat)
		}
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, mapErr(err)
	}
	var out []model.LegacyOrder
	err := q.Order("created_at DESC, id DESC").Limit(p.Limit).Offset(p.Offset).Find(&out).Error
	if err != nil {
		return nil, 0, mapErr(err)
	}
	return out, total, nil
}

// legacySalesCond 是历史订单里算销售额的：新购、续费、升级，已完成或已抵扣（付过款），paid_at 落在 [from, to)；与 orders 的 salesOrderCond 同口径。
const legacySalesCond = `status IN ('completed', 'offset') AND kind IN ('new', 'renewal', 'upgrade') AND paid_at >= ? AND paid_at < ?`

// LegacySalesByKind 一条 SQL 按类型汇总历史订单的金额与单数。
func (r *Repo) LegacySalesByKind(ctx context.Context, from, to time.Time) ([]SalesKindRow, error) {
	var out []SalesKindRow
	err := r.d.Conn(ctx).Raw(`
		SELECT kind, coalesce(sum(total_amount), 0) AS amount, count(*) AS orders
		  FROM legacy_orders
		 WHERE `+legacySalesCond+`
		 GROUP BY kind`, from, to).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// LegacyPlanRow 是历史订单按套餐名汇总的一行（旧系统没有面板的套餐 id，按名字归并）。
type LegacyPlanRow struct {
	Name   string          `gorm:"column:name"`
	Amount decimal.Decimal `gorm:"column:amount"`
	Orders int64           `gorm:"column:orders"`
}

// LegacySalesByPlan 一条 SQL 按套餐名汇总历史订单的金额与单数。
func (r *Repo) LegacySalesByPlan(ctx context.Context, from, to time.Time) ([]LegacyPlanRow, error) {
	var out []LegacyPlanRow
	err := r.d.Conn(ctx).Raw(`
		SELECT coalesce(plan_name, '未知套餐') AS name, sum(total_amount) AS amount, count(*) AS orders
		  FROM legacy_orders
		 WHERE `+legacySalesCond+`
		 GROUP BY 1`, from, to).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// LegacyLastPaidRow 是一个用户最近一笔历史新购或续费的总额与旧系统余额抵扣（两列分开取，金额在 service 里用 decimal 加）。
type LegacyLastPaidRow struct {
	UserID  uuid.UUID       `gorm:"column:user_id"`
	Total   decimal.Decimal `gorm:"column:total_amount"`
	Balance decimal.Decimal `gorm:"column:balance_amount"`
}

// LegacyLastPaidByUser 一条 SQL 取每个用户最近一笔种类在 kinds 里、已完成的历史订单（走 legacy_orders_user_idx）。
// positiveTotal 时只认总额（渠道实收）大于 0 的单（仪表盘估续费额）；否则不按金额过滤，实付为 0 的单也是最近一笔
// （换套餐要分清「付了 0」与「没有记录」，PR #73 补审 B1）。ids 或 kinds 为空不查库。
func (r *Repo) LegacyLastPaidByUser(ctx context.Context, ids []uuid.UUID, kinds []string, positiveTotal bool) ([]LegacyLastPaidRow, error) {
	if len(ids) == 0 || len(kinds) == 0 {
		return nil, nil
	}
	paid := ""
	if positiveTotal {
		paid = " AND total_amount > 0"
	}
	var out []LegacyLastPaidRow
	err := r.d.Conn(ctx).Raw(`
		SELECT DISTINCT ON (user_id) user_id, total_amount, balance_amount
		  FROM legacy_orders
		 WHERE user_id IN ? AND kind IN ? AND status = 'completed'`+paid+`
		 ORDER BY user_id, paid_at DESC, source_order_id DESC`, ids, kinds).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

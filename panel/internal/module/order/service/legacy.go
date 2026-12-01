package service

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/order/model"
	"github.com/aegispanel/aegis/internal/module/order/repo"
)

// 迁入的旧系统历史订单（V-79）：只读留档，不进账本与巡检；种类与状态是迁入时归一后的取值，见迁移 00098。
var (
	legacyKinds    = []string{"new", "renewal", "upgrade", "reset_traffic"}
	legacyStatuses = []string{"completed", "cancelled", "offset"}
)

// LegacyOrderView 是一条历史订单的显示形状。
type LegacyOrderView struct {
	ID               uuid.UUID
	TradeNo          string
	Kind             string
	Status           string
	PlanName         *string
	Period           string
	TotalAmount      decimal.Decimal
	DiscountAmount   decimal.Decimal
	HandlingAmount   decimal.Decimal
	BalanceAmount    decimal.Decimal
	PaymentName      *string
	CommissionAmount decimal.Decimal
	CreatedAt        time.Time
	PaidAt           *time.Time
	// UserID 与 UserEmail 只有后台列表填
	UserID    uuid.UUID
	UserEmail string
}

// LegacyOrderList 是历史订单的一页。
type LegacyOrderList struct {
	Orders []LegacyOrderView
	Total  int64
}

// LegacyFilter 是历史订单列表的筛选；Q 在后台按订单号或邮箱匹配，UserID 只有后台用（用户详情「历史订单」页签），用户端恒为本人。
type LegacyFilter struct {
	Statuses []string
	Kinds    []string
	Q        string
	UserID   *uuid.UUID
	Limit    int
	Offset   int
}

func legacyView(o model.LegacyOrder) LegacyOrderView {
	return LegacyOrderView{
		ID: o.ID, TradeNo: o.TradeNo, Kind: o.Kind, Status: o.Status, PlanName: o.PlanName, Period: o.Period,
		TotalAmount: o.TotalAmount, DiscountAmount: o.DiscountAmount, HandlingAmount: o.HandlingAmount,
		BalanceAmount: o.BalanceAmount, PaymentName: o.PaymentName, CommissionAmount: o.CommissionAmount,
		CreatedAt: o.CreatedAt, PaidAt: o.PaidAt, UserID: o.UserID,
	}
}

func legacyParams(f LegacyFilter) (repo.LegacyListParams, error) {
	statuses, err := normalizeAmong(f.Statuses, legacyStatuses, ErrUnknownStatus)
	if err != nil {
		return repo.LegacyListParams{}, err
	}
	kinds, err := normalizeAmong(f.Kinds, legacyKinds, ErrUnknownKind)
	if err != nil {
		return repo.LegacyListParams{}, err
	}
	limit, offset := page(f.Limit, f.Offset)
	return repo.LegacyListParams{Statuses: statuses, Kinds: kinds, Limit: limit, Offset: offset}, nil
}

// MyLegacyOrders 用户端「迁移前的订单」：本人的历史订单分页，新的在前。
func (s *Service) MyLegacyOrders(ctx context.Context, f LegacyFilter) (LegacyOrderList, error) {
	userID, err := customerUser(ctx)
	if err != nil {
		return LegacyOrderList{}, err
	}
	p, err := legacyParams(f)
	if err != nil {
		return LegacyOrderList{}, err
	}
	p.UserID = &userID
	return s.legacyPage(ctx, p, false)
}

// AdminLegacyOrders 后台历史订单列表：可按订单号或邮箱搜、按用户筛（走 legacy_orders_user_idx）。
func (s *Service) AdminLegacyOrders(ctx context.Context, f LegacyFilter) (LegacyOrderList, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return LegacyOrderList{}, err
	}
	p, err := legacyParams(f)
	if err != nil {
		return LegacyOrderList{}, err
	}
	p.UserID = f.UserID
	q := strings.TrimSpace(f.Q)
	if err := rejectNUL("q", q); err != nil {
		return LegacyOrderList{}, err
	}
	if q != "" {
		ids, err := s.users.IDsByEmail(ctx, q, adminEmailMatchMax)
		if err != nil {
			return LegacyOrderList{}, err
		}
		p.TradeNoLike = q
		p.UserIDs = ids
	}
	return s.legacyPage(ctx, p, true)
}

func (s *Service) legacyPage(ctx context.Context, p repo.LegacyListParams, withUser bool) (LegacyOrderList, error) {
	rows, total, err := s.repo.ListLegacyOrders(ctx, p)
	if err != nil {
		return LegacyOrderList{}, err
	}
	out := LegacyOrderList{Orders: make([]LegacyOrderView, 0, len(rows)), Total: total}
	var emails map[uuid.UUID]string
	if withUser && len(rows) > 0 {
		ids := make([]uuid.UUID, len(rows))
		for i, r := range rows {
			ids[i] = r.UserID
		}
		if emails, err = s.users.Emails(ctx, ids); err != nil {
			return LegacyOrderList{}, err
		}
	}
	for _, r := range rows {
		v := legacyView(r)
		if withUser {
			v.UserEmail = emails[r.UserID]
		} else {
			v.UserID = uuid.Nil
		}
		out.Orders = append(out.Orders, v)
	}
	return out, nil
}

// LegacyLastPaidByUser 取每个用户最近一笔历史新购或续费的总额，给仪表盘到期前瞻在没有面板订单时估续费额。
func (s *Service) LegacyLastPaidByUser(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	return s.legacyLastPaid(ctx, userIDs, []string{"new", "renewal"}, false)
}

// legacyLastPaid 取每个用户最近一笔种类在 kinds 里、已完成且金额大于 0 的历史订单的金额（用户 id → 元）：
// 总额（渠道实收），withBalance 时加上旧系统的余额抵扣。
func (s *Service) legacyLastPaid(ctx context.Context, userIDs []uuid.UUID, kinds []string, withBalance bool) (map[uuid.UUID]decimal.Decimal, error) {
	rows, err := s.repo.LegacyLastPaidByUser(ctx, userIDs, kinds, withBalance)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]decimal.Decimal, len(rows))
	for _, r := range rows {
		amount := r.Total
		if withBalance {
			amount = amount.Add(r.Balance)
		}
		out[r.UserID] = amount
	}
	return out, nil
}

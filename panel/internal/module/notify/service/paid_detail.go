package service

import (
	"context"
	"strconv"
	"strings"
	"time"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"
)

// paidContext 是收款提醒里「这个用户现在什么样」的上下文：按用户批量读一次，读不到的项缺着、渲染时写「—」。
type paidContext struct {
	subs       map[uuid.UUID]*subsvc.Summary
	balances   map[uuid.UUID]decimal.Decimal
	registered map[uuid.UUID]time.Time
}

// loadPaidContext 批量读收款提醒用的用户上下文（订阅摘要、余额、注册时间）。
// 这些只是给管理员看的上下文，任何一项读失败只记 Warn、对应变量写「—」，不拦收款提醒本身。
func (s *Service) loadPaidContext(ctx context.Context, uids []uuid.UUID) paidContext {
	lg := plog.From(ctx)
	var pc paidContext
	if s.summaries != nil {
		if m, err := s.summaries.SummariesByUsers(ctx, uids); err != nil {
			lg.Warn("notify: 收款提醒读订阅摘要失败", zap.Error(err))
		} else {
			pc.subs = map[uuid.UUID]*subsvc.Summary{}
			for id, us := range m {
				if us.Current != nil && us.Current.State == subsvc.StateLive {
					pc.subs[id] = us.Current
				}
			}
		}
	}
	if s.balances != nil {
		if m, err := s.balances.UserBalances(ctx, uids); err != nil {
			lg.Warn("notify: 收款提醒读余额失败", zap.Error(err))
		} else {
			pc.balances = m
		}
	}
	if s.regAt != nil {
		if m, err := s.regAt.RegisteredAt(ctx, uids); err != nil {
			lg.Warn("notify: 收款提醒读注册时间失败", zap.Error(err))
		} else {
			pc.registered = m
		}
	}
	return pc
}

// paidVars 拼一张订单的收款提醒变量（email 为管理员群组看的完整邮箱，用户 11-26 定）。
// 套餐前缀（流量重置 · 等）由调用方另加；站点时区读不到时用 loc（调用方传扫描用的那个）。
func paidVars(p ordersvc.PaidNotice, plan, email string, pc paidContext, loc *time.Location) map[string]string {
	dash := func(s string) string {
		if s == "" {
			return "—"
		}
		return s
	}
	if email == "" {
		email = "—"
	}
	traffic, expires := "—", "—"
	if cur := pc.subs[p.UserID]; cur != nil {
		traffic = ticketTraffic(cur)
		expires = paidExpiry(cur.PeriodEnd, cur.Permanent, loc)
	}
	balance := "—"
	if b, ok := pc.balances[p.UserID]; ok {
		balance = b.StringFixed(2) + " 元"
	}
	registered := "—"
	if t, ok := pc.registered[p.UserID]; ok {
		registered = t.In(loc).Format("2006-01-02 15:04")
	}
	paidAt := "—"
	if !p.PaidAt.IsZero() {
		paidAt = noticeTime(p.PaidAt, loc)
	}
	return map[string]string{
		"order_no":      p.OrderNo,
		"amount":        paidAmount(p),
		"plan":          plan,
		"email":         email,
		"kind":          paidKindLabel(p.Kind),
		"cycle":         paidCycleLabel(p.Interval, p.IntervalCount),
		"channel":       paidChannel(p),
		"channel_no":    dash(p.ProviderPayment),
		"paid_at":       paidAt,
		"breakdown":     paidBreakdown(p),
		"expires_at":    expires,
		"traffic":       traffic,
		"balance":       balance,
		"registered_at": registered,
	}
}

// paidKindLabel 是订单种类的中文名（与后台订单列表的「类型」一致）。
func paidKindLabel(kind string) string {
	switch kind {
	case ordersvc.KindNew:
		return "新购"
	case ordersvc.KindRenewal:
		return "续费"
	case ordersvc.KindUpgrade:
		return "换套餐"
	case ordersvc.KindStack:
		return "叠加"
	case ordersvc.KindTrafficReset:
		return "流量重置"
	case ordersvc.KindBoost:
		return "流量加油包"
	case ordersvc.KindNode:
		return "独立节点"
	case ordersvc.KindTopup:
		return "充值"
	case "":
		return "—"
	}
	return kind
}

// paidCycleLabel 是计费周期：月付 / 季付 / 半年付 / 年付（与后台订单列表同口径），其余写「N 个月」等；没有快照写「—」。
func paidCycleLabel(interval string, count int) string {
	if count <= 0 {
		count = 1
	}
	n := strconv.Itoa(count)
	switch interval {
	case "month":
		switch count {
		case 1:
			return "月付"
		case 3:
			return "季付"
		case 6:
			return "半年付"
		case 12:
			return "年付"
		}
		return n + " 个月"
	case "quarter":
		if count == 1 {
			return "季付"
		}
		return n + " 个季度"
	case "year":
		if count == 1 {
			return "年付"
		}
		return n + " 年"
	case "week":
		return n + " 周"
	case "day":
		return n + " 天"
	case "one_time":
		return "一次性"
	}
	return "—"
}

// methodLabels 是支付方式的中文名；不认识的原样显示。
var methodLabels = map[string]string{"alipay": "支付宝", "wxpay": "微信支付", "offline": "线下收款"}

// paidChannel 是「渠道名 · 方式」；余额付满的单没有收款记录，写「余额支付」。
func paidChannel(p ordersvc.PaidNotice) string {
	if p.ProviderName == "" {
		if p.BalanceApplied.IsPositive() {
			return "余额支付"
		}
		return "—"
	}
	if m := methodLabels[p.Method]; m != "" && p.Method != "offline" {
		return p.ProviderName + " · " + m
	}
	if p.Method != "" && p.Method != "offline" && methodLabels[p.Method] == "" {
		return p.ProviderName + " · " + p.Method
	}
	return p.ProviderName
}

// paidBreakdown 是金额明细一行：「原价 X，优惠 −Y，余额抵扣 −Z，渠道实付 W」，为零的项不写；全是零写「—」。
func paidBreakdown(p ordersvc.PaidNotice) string {
	var parts []string
	if p.Subtotal.IsPositive() {
		parts = append(parts, "原价 "+p.Subtotal.StringFixed(2))
	}
	if p.Discount.IsPositive() {
		parts = append(parts, "优惠 −"+p.Discount.StringFixed(2))
	}
	if p.BalanceApplied.IsPositive() {
		parts = append(parts, "余额抵扣 −"+p.BalanceApplied.StringFixed(2))
	}
	if p.Payable.IsPositive() {
		parts = append(parts, "渠道实付 "+p.Payable.StringFixed(2))
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, "，")
}

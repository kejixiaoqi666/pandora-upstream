package service

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/shopspring/decimal"
)

// 本文件是每日日报（用户 2026-11-29 定：每天站点时间 9 点后发昨日日报到管理员群组的日报话题）。
// 默认内容必须与迁移 00176 的种子逐字一致（TestSeedTemplatesMatchRegistry 对照）。

// codeAdminDailyReport 是每日日报模板；开关 telegram.admin_daily_report，缺省关。
const codeAdminDailyReport = "admin.daily_report"

func init() {
	templateDefs = append(templateDefs, templateDef{
		Code:        codeAdminDailyReport,
		Channel:     ChannelTelegram,
		Category:    categoryTransactional,
		Description: "每天站点时间 9 点后发一条昨日日报到管理员群组（后台「Telegram · 机器人与群组」的每日日报开着时）：收入、新购续费单数、新注册、工单、节点在线，与前一天对比",
		Allowed: []string{"date", "revenue", "revenue_orders", "revenue_topup", "new_orders", "renew_orders",
			"signups", "tickets_new", "tickets_open", "nodes"},
		Subject: "📊 日报 · {{date}}",
		Body: `💰 收入：{{revenue}}
　🛒 订单：{{revenue_orders}}
　👛 充值：{{revenue_topup}}

🆕 新购：{{new_orders}}
🔁 续费：{{renew_orders}}
👤 新注册：{{signups}}
🎫 新工单：{{tickets_new}}
⏳ 待处理工单：{{tickets_open}}
🖥️ 节点在线：{{nodes}}`,
	})
	sampleVars["date"] = "2026-11-28"
	sampleVars["revenue"] = "1288.00 元（↑ 120.00 元，+10.3%）"
	sampleVars["revenue_orders"] = "1088.00 元（↑ 100.00 元）"
	sampleVars["revenue_topup"] = "200.00 元（↑ 20.00 元）"
	sampleVars["new_orders"] = "12 单（↑ 3）"
	sampleVars["renew_orders"] = "30 单（↓ 2）"
	sampleVars["signups"] = "25（持平）"
	sampleVars["tickets_new"] = "4（↓ 1）"
	sampleVars["tickets_open"] = "2"
	sampleVars["nodes"] = "48 / 50"
}

// DailyDay 是某一天（站点时区）的日报数字。
type DailyDay struct {
	OrderRevenue decimal.Decimal // 套餐订单实付（新购、续费、换套餐、加油包）
	TopupRevenue decimal.Decimal // 余额充值实付
	NewOrders    int64
	RenewOrders  int64
	Signups      int64
	TicketsNew   int64
}

// DailyReport 是 report 交给 notify 的昨日日报：昨日与前日对比，待处理工单与节点在线是发送时的快照。
type DailyReport struct {
	Date        time.Time // 昨日零点（站点时区）
	Day, Prev   DailyDay
	TicketsOpen int64
	NodesOnline int64
	NodesTotal  int64
}

// AdminDailyReportEnabled 报告日报此刻能不能发：开关开着、配了管理员群组。report 先问它，关着就不去算统计。
func (s *Service) AdminDailyReportEnabled(ctx context.Context) (bool, error) {
	ex, err := s.settings.TelegramExtras(ctx)
	if err != nil || !ex.AdminDailyReport {
		return false, err
	}
	_, ok, err := s.adminChat(ctx)
	return ok, err
}

// NotifyAdminsDaily 写一条昨日日报到管理员群组；去重键 daily-report:<日期>，同一天只发一次。
// 开关关着或没配管理员群组时什么都不写、返回 false。
func (s *Service) NotifyAdminsDaily(ctx context.Context, r DailyReport) (bool, error) {
	if r.Date.IsZero() {
		return false, errs.Wrap(errs.Internal, fmt.Errorf("notify: 日报缺日期"))
	}
	on, err := s.AdminDailyReportEnabled(ctx)
	if err != nil || !on {
		return false, err
	}
	chatID, ok, err := s.adminChat(ctx)
	if err != nil || !ok {
		return false, err
	}
	date := r.Date.Format(time.DateOnly)
	d, p := r.Day, r.Prev
	total, prevTotal := d.OrderRevenue.Add(d.TopupRevenue), p.OrderRevenue.Add(p.TopupRevenue)
	notice := adminNotice{
		Code: codeAdminDailyReport,
		Vars: map[string]string{
			"date":           date,
			"revenue":        moneyDelta(total, prevTotal, true),
			"revenue_orders": moneyDelta(d.OrderRevenue, p.OrderRevenue, false),
			"revenue_topup":  moneyDelta(d.TopupRevenue, p.TopupRevenue, false),
			"new_orders":     countDelta(d.NewOrders, p.NewOrders, " 单"),
			"renew_orders":   countDelta(d.RenewOrders, p.RenewOrders, " 单"),
			"signups":        countDelta(d.Signups, p.Signups, ""),
			"tickets_new":    countDelta(d.TicketsNew, p.TicketsNew, ""),
			"tickets_open":   strconv.FormatInt(r.TicketsOpen, 10),
			"nodes":          strconv.FormatInt(r.NodesOnline, 10) + " / " + strconv.FormatInt(r.NodesTotal, 10),
		},
		Key: "daily-report:" + date,
	}
	var sent bool
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		var err error
		sent, err = s.writeAdminNotice(ctx, chatID, notice)
		return err
	})
	return sent, err
}

// moneyDelta 写「128.00 元（↑ 20.00 元）」；withPct 时前一天非 0 再带百分比。
func moneyDelta(cur, prev decimal.Decimal, withPct bool) string {
	out := cur.StringFixed(2) + " 元"
	diff := cur.Sub(prev)
	switch diff.Sign() {
	case 0:
		return out + "（持平）"
	case 1:
		out += "（↑ " + diff.StringFixed(2) + " 元"
	default:
		out += "（↓ " + diff.Neg().StringFixed(2) + " 元"
	}
	if withPct && prev.Sign() > 0 {
		pct := diff.Div(prev).Mul(decimal.NewFromInt(100))
		sign := "+"
		if pct.Sign() < 0 {
			sign = ""
		}
		out += "，" + sign + pct.StringFixed(1) + "%"
	}
	return out + "）"
}

// countDelta 写「12 单（↑ 3）」。
func countDelta(cur, prev int64, unit string) string {
	out := strconv.FormatInt(cur, 10) + unit
	switch diff := cur - prev; {
	case diff > 0:
		return out + "（↑ " + strconv.FormatInt(diff, 10) + "）"
	case diff < 0:
		return out + "（↓ " + strconv.FormatInt(-diff, 10) + "）"
	}
	return out + "（持平）"
}

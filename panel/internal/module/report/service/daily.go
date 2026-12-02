package service

import (
	"context"
	"time"

	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"go.uber.org/zap"
)

// dailyReportHour 是站点时间几点之后发昨日日报（用户 2026-11-29 定：每天 9:00）。
const dailyReportHour = 9

// RunDailyReport 是 report:daily_report（每小时一次）调的：站点时间不到 9 点直接返回；
// 到了就算昨日与前日的数字交给 notify，notify 按「daily-report:<日期>」去重，同一天只发一次。
// 开关关着或没配管理员群组时不算统计。
func (s *Service) RunDailyReport(ctx context.Context) error {
	loc, err := s.location(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	if now.In(loc).Hour() < dailyReportHour {
		return nil
	}
	on, err := s.deps.Notices.AdminDailyReportEnabled(ctx)
	if err != nil || !on {
		return err
	}
	today := midnight(now, loc)
	yesterday, before := addDays(today, -1), addDays(today, -2)

	day, err := s.dailyDay(ctx, yesterday, today)
	if err != nil {
		return err
	}
	prev, err := s.dailyDay(ctx, before, yesterday)
	if err != nil {
		return err
	}
	tickets, err := s.deps.Tickets.OpenTicketStats(ctx, now)
	if err != nil {
		return err
	}
	nodes, err := s.deps.Nodes.ReportNodeCounts(ctx, now)
	if err != nil {
		return err
	}
	sent, err := s.deps.Notices.NotifyAdminsDaily(ctx, notifysvc.DailyReport{
		Date: yesterday, Day: day, Prev: prev,
		TicketsOpen: tickets.Count, NodesOnline: nodes.Online, NodesTotal: nodes.Total,
	})
	if err != nil {
		return err
	}
	if sent {
		plog.From(ctx).Info("report: 已写入每日日报", zap.String("date", yesterday.Format(time.DateOnly)))
	}
	return nil
}

// dailyDay 算 [from, to) 这一天的日报数字。新注册用「from 起至今」减「to 起至今」得出。
func (s *Service) dailyDay(ctx context.Context, from, to time.Time) (notifysvc.DailyDay, error) {
	var d notifysvc.DailyDay
	sales, err := s.deps.Orders.SalesBreakdown(ctx, from, to)
	if err != nil {
		return d, err
	}
	for _, k := range sales.Kinds {
		d.OrderRevenue = d.OrderRevenue.Add(k.Amount)
		switch k.Kind {
		case "new":
			d.NewOrders += k.Orders
		case "renewal":
			d.RenewOrders += k.Orders
		}
	}
	topup, err := s.deps.Orders.TopupTotals(ctx, from, to)
	if err != nil {
		return d, err
	}
	d.TopupRevenue = topup.Amount
	sinceFrom, err := s.deps.Users.ReportUserCounts(ctx, from, from)
	if err != nil {
		return d, err
	}
	sinceTo, err := s.deps.Users.ReportUserCounts(ctx, to, to)
	if err != nil {
		return d, err
	}
	d.Signups = max(sinceFrom.CreatedSince-sinceTo.CreatedSince, 0)
	if d.TicketsNew, err = s.deps.Tickets.TicketsCreated(ctx, from, to); err != nil {
		return d, err
	}
	return d, nil
}

package service

// 分销中心的统计（用户 12-04 要）：今天、近 7 天、本月、累计的开通与续费份数、花费、销毁退回，外加近 30 天每天一行。
// 按站点时区的自然日算；只读，暂停中的分销商也能看。

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// StatsDays 是统计里按天列出的天数。
const StatsDays = 30

// statsEpoch 是「累计」从哪天数起（早于任何分销单）。
var statsEpoch = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// StatsTotals 是一段时间的合计。
type StatsTotals struct {
	Opened    int
	Renewed   int
	Spent     decimal.Decimal
	Refunded  decimal.Decimal
	Destroyed int
}

func (t *StatsTotals) add(d ordersvc.ResellerDay) {
	t.Opened += d.Opened
	t.Renewed += d.Renewed
	t.Spent = t.Spent.Add(d.Spent)
	t.Refunded = t.Refunded.Add(d.Refunded)
	t.Destroyed += d.Destroyed
}

func zeroTotals() StatsTotals { return StatsTotals{Spent: decimal.Zero, Refunded: decimal.Zero} }

// StatsDay 是统计里的一天；Date 是站点时区的日期（YYYY-MM-DD）。
type StatsDay struct {
	Date string
	StatsTotals
}

// Stats 是分销中心统计。
type Stats struct {
	Today, Week, Month, All StatsTotals
	// Days 是近 StatsDays 天（含今天），旧的在前，没有数的日子也列出（全零）
	Days []StatsDay
}

// MyStats 是分销商自己的统计。
func (s *Service) MyStats(ctx context.Context) (Stats, error) {
	p, err := s.requireReseller(ctx)
	if err != nil {
		return Stats{}, err
	}
	return s.statsOf(ctx, p.UserID)
}

// AdminResellerStats 是后台看某个分销商的统计，与他自己在分销中心看到的同一份；不是分销商回 NotFound。
func (s *Service) AdminResellerStats(ctx context.Context, userID uuid.UUID) (Stats, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return Stats{}, err
	}
	if _, ok, err := s.repo.Reseller(ctx, userID, false); err != nil {
		return Stats{}, err
	} else if !ok {
		return Stats{}, errs.New(errs.NotFound)
	}
	return s.statsOf(ctx, userID)
}

func (s *Service) statsOf(ctx context.Context, userID uuid.UUID) (Stats, error) {
	loc, err := s.siteLocation(ctx)
	if err != nil {
		return Stats{}, err
	}
	rows, err := s.orders.ResellerDaily(ctx, userID, statsEpoch, loc.String())
	if err != nil {
		return Stats{}, err
	}
	return buildStats(rows, s.clock().In(loc)), nil
}

// siteLocation 是站点时区；没设或认不出按 UTC。
func (s *Service) siteLocation(ctx context.Context) (*time.Location, error) {
	site, err := s.settings.Site(ctx)
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(site.Timezone)
	if err != nil || site.Timezone == "" {
		return time.UTC, nil
	}
	return loc, nil
}

// buildStats 把按天的汇总折成各时间段合计与近 30 天序列；now 已在站点时区。
func buildStats(rows []ordersvc.ResellerDay, now time.Time) Stats {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	weekStart := today.AddDate(0, 0, -6)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	seriesStart := today.AddDate(0, 0, -(StatsDays - 1))
	out := Stats{Today: zeroTotals(), Week: zeroTotals(), Month: zeroTotals(), All: zeroTotals()}
	byDay := map[string]ordersvc.ResellerDay{}
	for _, r := range rows {
		// 库里出的是不带时区的日期，按 UTC 零点读
		d := time.Date(r.Day.Year(), r.Day.Month(), r.Day.Day(), 0, 0, 0, 0, time.UTC)
		out.All.add(r)
		if !d.Before(monthStart) {
			out.Month.add(r)
		}
		if !d.Before(weekStart) {
			out.Week.add(r)
		}
		if d.Equal(today) {
			out.Today.add(r)
		}
		if !d.Before(seriesStart) {
			byDay[d.Format(time.DateOnly)] = r
		}
	}
	out.Days = make([]StatsDay, 0, StatsDays)
	for i := range StatsDays {
		key := seriesStart.AddDate(0, 0, i).Format(time.DateOnly)
		day := StatsDay{Date: key, StatsTotals: zeroTotals()}
		if r, ok := byDay[key]; ok {
			day.add(r)
		}
		out.Days = append(out.Days, day)
	}
	return out
}

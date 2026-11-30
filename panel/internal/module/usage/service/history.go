package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/usage/repo"
)

const (
	// TrafficHistoryDays 是订阅流量历史按日回看的天数（含今天，北京时间）。
	TrafficHistoryDays = 31
	// TrafficHistoryHours 是按小时回看的小时数（含当前这一小时）。
	TrafficHistoryHours = 72
)

// TrafficPoint 是一个时间桶里的字节；At 对按日是当天零点（北京时间日期），对按小时是该小时整点。
type TrafficPoint struct {
	At       time.Time
	Upload   int64
	Download int64
	Billed   int64
}

// TrafficHistory 是一份订阅经节点的流量历史，两个序列都是连续的、时间升序，没有流量的桶补 0。
type TrafficHistory struct {
	Daily  []TrafficPoint
	Hourly []TrafficPoint
}

// SubscriptionTraffic 读一份订阅近 TrafficHistoryDays 天的按日与近 TrafficHistoryHours 小时的按小时流量（上行、下行为实际字节，Billed 为乘倍率后扣的字节）。
// 订阅不存在或没有流量时两个序列全是 0，不报错。
func (s *Service) SubscriptionTraffic(ctx context.Context, subID uuid.UUID) (TrafficHistory, error) {
	now := s.now()
	hourNow := now.UTC().Truncate(time.Hour)
	hourSince := hourNow.Add(-(TrafficHistoryHours - 1) * time.Hour)
	today := usageDay(now)
	daySince := time.Date(today.Year(), today.Month(), today.Day()-(TrafficHistoryDays-1), 0, 0, 0, 0, usageLoc)

	hourRows, err := s.repo.SubscriptionTrafficHourly(ctx, subID, hourSince)
	if err != nil {
		return TrafficHistory{}, err
	}
	dayRows, err := s.repo.SubscriptionTrafficDaily(ctx, subID, daySince)
	if err != nil {
		return TrafficHistory{}, err
	}

	hours := make(map[int64]repo.TrafficBucket, len(hourRows))
	for _, r := range hourRows {
		hours[r.At.UTC().Unix()] = r
	}
	days := make(map[string]repo.TrafficBucket, len(dayRows))
	for _, r := range dayRows {
		days[r.At.Format(time.DateOnly)] = r
	}

	out := TrafficHistory{Daily: make([]TrafficPoint, 0, TrafficHistoryDays), Hourly: make([]TrafficPoint, 0, TrafficHistoryHours)}
	for i := 0; i < TrafficHistoryDays; i++ {
		d := time.Date(daySince.Year(), daySince.Month(), daySince.Day()+i, 0, 0, 0, 0, usageLoc)
		b := days[d.Format(time.DateOnly)]
		out.Daily = append(out.Daily, TrafficPoint{At: d, Upload: b.Upload, Download: b.Download, Billed: b.Billed})
	}
	for i := 0; i < TrafficHistoryHours; i++ {
		h := hourSince.Add(time.Duration(i) * time.Hour)
		b := hours[h.Unix()]
		out.Hourly = append(out.Hourly, TrafficPoint{At: h, Upload: b.Upload, Download: b.Download, Billed: b.Billed})
	}
	return out, nil
}

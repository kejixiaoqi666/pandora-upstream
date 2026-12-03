package service

import (
	"testing"
	"time"
)

// TestNextGrantTrafficEnd：锚点之后第一个晚于 now 的月度边界，每次从锚点加 k 个月（AddDate，与套餐计费周期同口径）。
func TestNextGrantTrafficEnd(t *testing.T) {
	mid := time.Date(2026, 1, 15, 8, 30, 0, 0, time.UTC)
	jan31 := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name            string
		anchor, now, at time.Time
	}{
		{"买的那一刻", mid, mid, time.Date(2026, 2, 15, 8, 30, 0, 0, time.UTC)},
		{"边界前一分钟", mid, time.Date(2026, 2, 15, 8, 29, 0, 0, time.UTC), time.Date(2026, 2, 15, 8, 30, 0, 0, time.UTC)},
		{"恰在边界", mid, time.Date(2026, 2, 15, 8, 30, 0, 0, time.UTC), time.Date(2026, 3, 15, 8, 30, 0, 0, time.UTC)},
		{"跨年、月初", mid, time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 6, 15, 8, 30, 0, 0, time.UTC)},
		{"跨年、月中之后", mid, time.Date(2027, 6, 20, 0, 0, 0, 0, time.UTC), time.Date(2027, 7, 15, 8, 30, 0, 0, time.UTC)},
		{"1/31 第一期", jan31, jan31, time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC)},
		{"1/31 第二期不漂移", jan31, time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC), time.Date(2026, 3, 31, 10, 0, 0, 0, time.UTC)},
		{"1/31 四月", jan31, time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC), time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)},
		{"闰年 2/29", time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC), time.Date(2029, 2, 28, 12, 0, 0, 0, time.UTC), time.Date(2029, 3, 1, 0, 0, 0, 0, time.UTC)},
		{"锚点不是 UTC", time.Date(2026, 1, 31, 23, 30, 0, 0, time.FixedZone("CST", 8*3600)), time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 3, 3, 15, 30, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		if got := nextGrantTrafficEnd(c.anchor, c.now); !got.Equal(c.at) {
			t.Errorf("%s：得 %v 期望 %v", c.name, got, c.at)
		}
	}
}

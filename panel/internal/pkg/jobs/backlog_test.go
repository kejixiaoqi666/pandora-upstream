package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
)

type fakeBacklogAlerts struct{ calls []string }

func (f *fakeBacklogAlerts) RaiseRetentionBacklog(_ context.Context, task string, days int, day string) error {
	f.calls = append(f.calls, task+"@"+day)
	return nil
}

// 连续 3 天删到上限才告警；中间有一天删完了就重新数；没删到上限的任务不记。
func TestBacklogMiddlewareAlertsAfterStreak(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	alerts := &fakeBacklogAlerts{}
	day := time.Date(2026, 11, 1, 3, 44, 0, 0, time.UTC)
	mw := BacklogMiddleware(rdb, alerts, func() time.Time { return day })
	full := func(context.Context, int) (int64, error) { return 10, nil }
	partial := func(context.Context, int) (int64, error) { return 3, nil }
	runDay := func(d time.Time, purge func(context.Context, int) (int64, error)) {
		t.Helper()
		day = d
		mr.FastForward(24 * time.Hour)
		h := mw(asynq.HandlerFunc(func(ctx context.Context, _ *asynq.Task) error {
			_, err := PurgeInBatches(ctx, 10, 2, purge)
			return err
		}))
		if err := h.ProcessTask(context.Background(), asynq.NewTask("retention:demo", nil)); err != nil {
			t.Fatal(err)
		}
	}
	base := day
	runDay(base, full)
	runDay(base.AddDate(0, 0, 1), full)
	runDay(base.AddDate(0, 0, 2), partial) // 这天删完了：断了
	runDay(base.AddDate(0, 0, 3), full)
	runDay(base.AddDate(0, 0, 4), full)
	if len(alerts.calls) != 0 {
		t.Fatalf("没连满 3 天不该告警：%v", alerts.calls)
	}
	runDay(base.AddDate(0, 0, 5), full)
	if len(alerts.calls) != 1 || alerts.calls[0] != "retention:demo@20261106" {
		t.Fatalf("连续 3 天删到上限应告警一次：%v", alerts.calls)
	}
}

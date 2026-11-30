package jobs

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 保留期清理跟不上的告警（规划「收敛方案」第 6 步）：每天一次的清理任务里，只要有一张表这一轮删到了批数上限
// （PurgeInBatches 调满 maxBatches 次、每次都是满批），就在 Redis 记一笔当天的「删到上限」；
// 连续 BacklogStreakDays 天都删到上限，说明每天写进来的比删掉的多，过期数据在堆积，经 BacklogAlerter 进告警中心。
// 只按任务类型记，不细到表：一个任务里哪张表撑满了看任务日志（各 task 的完成日志带每张表的删除行数）。

// BacklogStreakDays 是连续几天删到上限才告警。
const BacklogStreakDays = 3

// BacklogAlerter 收「某个清理任务连续几天删到上限」的告警；day 是 UTC 日期 yyyymmdd（告警按天去重）。
type BacklogAlerter interface {
	RaiseRetentionBacklog(ctx context.Context, task string, days int, day string) error
}

type backlogMark struct{ capped atomic.Bool }

type backlogKey struct{}

// markCapped 记下这一轮有一次分批清理删到了上限；ctx 里没有标记（单测、没装中间件）时什么都不做。
func markCapped(ctx context.Context) {
	if m, ok := ctx.Value(backlogKey{}).(*backlogMark); ok {
		m.capped.Store(true)
	}
}

func backlogDayKey(typ string, day time.Time) string {
	return "jobs:purge_capped:" + typ + ":" + day.UTC().Format("20060102")
}

// BacklogMiddleware 给每个任务的 ctx 放一个标记；任务成功结束且这一轮删到过上限时记当天一笔（留 BacklogStreakDays+1 天），
// 连续 BacklogStreakDays 天都有就告警。Redis 与告警出错只记 Warn，不改任务结果。now 为 nil 用 time.Now。
func BacklogMiddleware(rdb *redis.Client, alerts BacklogAlerter, now func() time.Time) asynq.MiddlewareFunc {
	if now == nil {
		now = time.Now
	}
	return func(next asynq.Handler) asynq.Handler {
		return asynq.HandlerFunc(func(ctx context.Context, t *asynq.Task) error {
			m := &backlogMark{}
			err := next.ProcessTask(context.WithValue(ctx, backlogKey{}, m), t)
			if err != nil || !m.capped.Load() {
				return err
			}
			if aerr := recordCapped(ctx, rdb, alerts, t.Type(), now().UTC()); aerr != nil {
				plog.From(ctx).Warn("记录保留期清理删到上限失败", zap.Error(aerr))
			}
			return nil
		})
	}
}

func recordCapped(ctx context.Context, rdb *redis.Client, alerts BacklogAlerter, typ string, today time.Time) error {
	plog.From(ctx).Warn("保留期清理删到了批数上限，剩下的留给明天", zap.String("task", typ))
	if err := rdb.Set(ctx, backlogDayKey(typ, today), 1, (BacklogStreakDays+1)*24*time.Hour).Err(); err != nil {
		return err
	}
	keys := make([]string, BacklogStreakDays)
	for i := range keys {
		keys[i] = backlogDayKey(typ, today.AddDate(0, 0, -i))
	}
	n, err := rdb.Exists(ctx, keys...).Result()
	if err != nil || n < BacklogStreakDays {
		return err
	}
	return alerts.RaiseRetentionBacklog(ctx, typ, BacklogStreakDays, today.Format("20060102"))
}

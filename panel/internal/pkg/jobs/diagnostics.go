package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// TaskTiming 是本次 worker 启动以来每种任务的累计观测，不含载荷、任务 id 或错误正文。
type TaskTiming struct {
	Count   int64
	Failed  int64
	Retried int64
	TotalMS float64
	MaxMS   float64
}

// WorkerSnapshot 是最近一次刷新，不代表没有失败或调度一定正常。
type WorkerSnapshot struct {
	At    time.Time
	Tasks map[string]TaskTiming
}

// Observer 在内存累计任务耗时，每 10 秒写一份短时快照；不往业务热路径加 Redis 往返。
type Observer struct {
	mu    sync.Mutex
	tasks map[string]TaskTiming
}

func NewObserver() *Observer { return &Observer{tasks: map[string]TaskTiming{}} }
func (o *Observer) Middleware(next asynq.Handler) asynq.Handler {
	return asynq.HandlerFunc(func(ctx context.Context, t *asynq.Task) (err error) {
		start := time.Now()
		completed := false
		defer func() {
			n, _ := asynq.GetRetryCount(ctx)
			o.record(t.Type(), time.Since(start), !completed || err != nil, n > 0)
		}()
		err = next.ProcessTask(ctx, t)
		completed = true
		return err
	})
}
func (o *Observer) record(typ string, d time.Duration, failed, retried bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	// 类型来自本机注册表；仍设上限，未知类型不让观测占满内存。
	if _, ok := o.tasks[typ]; !ok && len(o.tasks) >= 128 {
		return
	}
	v := o.tasks[typ]
	v.Count++
	if failed {
		v.Failed++
	}
	if retried {
		v.Retried++
	}
	ms := float64(d) / float64(time.Millisecond)
	v.TotalMS += ms
	if ms > v.MaxMS {
		v.MaxMS = ms
	}
	o.tasks[typ] = v
}
func (o *Observer) Snapshot(now time.Time) WorkerSnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := WorkerSnapshot{At: now, Tasks: make(map[string]TaskTiming, len(o.tasks))}
	for k, v := range o.tasks {
		out.Tasks[k] = v
	}
	return out
}

// WorkerDiagnosticsKey 与 Inspector 的 host/pid 对上，但 Redis key 不暴露机器名。
func WorkerDiagnosticsKey(host string, pid int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", host, pid)))
	return "jobs:diagnostics:v1:" + hex.EncodeToString(h[:16])
}

// Run 与 worker 生命周期一起退出；写失败只记录警告，不改变任务结果。TTL 防止旧进程假装仍在线。
func (o *Observer) Run(ctx context.Context, rdb *redis.Client, host string, pid int, log *zap.Logger) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	flush := func() {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, _ := json.Marshal(o.Snapshot(time.Now().UTC()))
		if err := rdb.Set(c, WorkerDiagnosticsKey(host, pid), raw, 45*time.Second).Err(); err != nil && ctx.Err() == nil {
			log.Warn("刷新 worker 诊断失败", zap.Error(err))
		}
	}
	flush()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			flush()
		}
	}
}

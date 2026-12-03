package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/jobs"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	reportsvc "github.com/aegispanel/aegis/internal/module/report/service"
)

// workerQueues 是 worker 处理的队列（与 worker.go 的 asynq.Config.Queues 同名）。
var workerQueues = []string{"critical", "default", "low"}

// reportQueues 让 report 的系统状态页读 asynq 队列：只读 Redis 里 asynq 自己的统计，不碰任务。
type reportQueues struct {
	in  *asynq.Inspector
	rdb *redis.Client
}

var _ reportsvc.TaskQueues = reportQueues{}

// TaskQueueStats 读三个队列的快照与在跑的 worker 数。还没进过任务的队列 asynq 不登记，按全 0 算。
// Inspector 不收 ctx：调用方的 5 秒探测期限管不到它，靠 Redis 客户端自己的读写超时兜底。
func (a reportQueues) TaskQueueStats(ctx context.Context) (reportsvc.TaskQueueStats, error) {
	if err := ctx.Err(); err != nil {
		return reportsvc.TaskQueueStats{}, err
	}
	servers, err := a.in.Servers()
	if err != nil {
		return reportsvc.TaskQueueStats{}, fmt.Errorf("读 worker 心跳: %w", err)
	}
	known, err := a.in.Queues()
	if err != nil {
		return reportsvc.TaskQueueStats{}, fmt.Errorf("读队列列表: %w", err)
	}
	out := reportsvc.TaskQueueStats{Workers: len(servers), Queues: make([]reportsvc.TaskQueue, 0, len(workerQueues))}
	for _, name := range workerQueues {
		q := reportsvc.TaskQueue{Name: name}
		if slices.Contains(known, name) {
			info, err := a.in.GetQueueInfo(name)
			if err != nil {
				return reportsvc.TaskQueueStats{}, fmt.Errorf("读队列 %s: %w", name, err)
			}
			q.Pending, q.Active, q.Retry, q.Archived = info.Pending, info.Active, info.Retry, info.Archived
			q.FailedToday, q.Latency, q.Paused = info.Failed, info.Latency, info.Paused
		}
		out.Queues = append(out.Queues, q)
	}
	return out, nil
}

// WorkerDiagnostics 只读目前 Inspector 仍列为在线的进程快照；45 秒后过期的不能当作全 0。
func (a reportQueues) WorkerDiagnostics(ctx context.Context) ([]reportsvc.DiagnosticField, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.rdb == nil {
		return nil, fmt.Errorf("worker 诊断快照存储未接入")
	}
	servers, err := a.in.Servers()
	if err != nil {
		return nil, err
	}
	out := []reportsvc.DiagnosticField{}
	totals := map[string]jobs.TaskTiming{}
	missing := 0
	for _, s := range servers {
		raw, err := a.rdb.Get(ctx, jobs.WorkerDiagnosticsKey(s.Host, s.PID)).Bytes()
		var snap jobs.WorkerSnapshot
		if err != nil || json.Unmarshal(raw, &snap) != nil || time.Since(snap.At) > 45*time.Second || snap.At.Before(s.Started) || snap.At.After(time.Now().Add(5*time.Second)) {
			missing++
			continue
		}
		for typ, v := range snap.Tasks {
			p := totals[typ]
			p.Count += v.Count
			p.Failed += v.Failed
			p.Retried += v.Retried
			p.TotalMS += v.TotalMS
			if v.MaxMS > p.MaxMS {
				p.MaxMS = v.MaxMS
			}
			totals[typ] = p
		}
	}
	state := reportsvc.StateOK
	if missing > 0 || len(servers) == 0 {
		state = reportsvc.StateUnknown
	}
	out = append(out, reportsvc.DiagnosticField{Section: "worker", Key: "task_coverage", Label: "任务耗时快照覆盖", Value: fmt.Sprintf("%d/%d", len(servers)-missing, len(servers)), Unit: "进程", Source: "在线 asynq worker；10 秒刷新、45 秒过期", State: state})
	types := make([]string, 0, len(totals))
	for t := range totals {
		types = append(types, t)
	}
	slices.Sort(types)
	for _, typ := range types {
		v := totals[typ]
		if v.Count == 0 {
			continue
		}
		out = append(out, reportsvc.DiagnosticField{Section: "worker", Key: "task:" + typ, Label: typ, Value: fmt.Sprintf("执行 %d 次 / 失败 %d / 重试执行 %d / 平均 %.2f ms / 最长 %.2f ms", v.Count, v.Failed, v.Retried, v.TotalMS/float64(v.Count), v.MaxMS), Source: "当前在线 worker 自启动起累计；10 秒刷新", State: state})
	}
	entries, err := a.in.SchedulerEntries()
	if err != nil {
		return out, err
	}
	var max time.Duration
	for _, e := range entries {
		if !e.Next.IsZero() {
			if late := time.Since(e.Next); late > max {
				max = late
			}
		}
	}
	f := reportsvc.DiagnosticField{Section: "worker", Key: "scheduler_delay", Label: "调度条目最久逾期（心跳快照）", Value: fmt.Sprintf("%.1f", max.Seconds()), Unit: "秒", Source: "asynq SchedulerEntries.Next；非执行排队耗时", State: reportsvc.StateOK}
	if len(entries) == 0 {
		f.State, f.Value = reportsvc.StateUnknown, "没有调度心跳条目"
	}
	out = append(out, f)
	return out, nil
}

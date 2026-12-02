package service

import (
	"context"
	"fmt"
	"time"
)

// 系统状态的「任务队列」一项：asynq 各队列的积压、重试、死信与当天失败数，加在跑的 worker 数。
// 发信、Telegram、插件投递、支付查单都走队列；队列停了用户收不到邮件，但面板别处看不出来（11-10 通知 P0 就是任务超时失败）。

// 阈值。
const (
	// 最老一条待处理任务等了这么久：worker 忙不过来告警；再久多半是 worker 卡死，判不可用。
	queueWarnLatency = 5 * time.Minute
	queueDownLatency = 30 * time.Minute
)

// TaskQueues 读 asynq 队列的当前状态，由 app 装配 asynq 的 Inspector 实现；可为 nil（该项显示状态未知）。
type TaskQueues interface {
	TaskQueueStats(ctx context.Context) (TaskQueueStats, error)
}

// TaskQueueStats 是各队列的快照与在跑的 worker 进程数（按心跳算）。
type TaskQueueStats struct {
	Workers int
	Queues  []TaskQueue
}

// TaskQueue 是一个队列的快照；FailedToday 是 asynq 按 UTC 日期计的当天失败次数（含之后重试成功的）。
type TaskQueue struct {
	Name        string
	Pending     int
	Active      int
	Retry       int
	Archived    int
	FailedToday int
	Latency     time.Duration
	Paused      bool
}

// queuesComponent 没有 worker 或最老一条等了 30 分钟为 down；等了 5 分钟、有在重试的、当天有失败的、有队列被暂停为 warn。
// 死信（archived）是累计数（asynq 留 90 天），只展示不参与判定，否则一次失败会让这一项黄三个月。
func (s *Service) queuesComponent(ctx context.Context) Component {
	c := Component{Key: "task_queues", State: StateUnknown, Metrics: map[string]any{}}
	if s.deps.Queues == nil {
		c.Message = "任务队列未接入"
		return c
	}
	st, err := s.deps.Queues.TaskQueueStats(ctx)
	if err != nil {
		c.Message = "读不到任务队列状态"
		return c
	}
	var pending, active, retry, archived, failed int
	var oldest time.Duration
	oldestQueue, paused := "", ""
	for _, q := range st.Queues {
		pending += q.Pending
		active += q.Active
		retry += q.Retry
		archived += q.Archived
		failed += q.FailedToday
		if q.Latency > oldest {
			oldest, oldestQueue = q.Latency, q.Name
		}
		if q.Paused && paused == "" {
			paused = q.Name
		}
	}
	c.Metrics = map[string]any{
		"workers":             st.Workers,
		"pending":             pending,
		"active":              active,
		"retry":               retry,
		"archived":            archived,
		"failed_today":        failed,
		"oldest_wait_seconds": int(oldest / time.Second),
	}
	c.State = StateOK
	switch {
	case st.Workers == 0:
		c.State, c.Message = StateDown, "没有在运行的 worker，邮件、Telegram 与后台任务都不会处理，检查 pandora-worker"
	case oldest >= queueDownLatency:
		c.State, c.Message = StateDown, fmt.Sprintf("队列 %s 最老一条任务已等 %d 分钟，worker 可能卡住了", oldestQueue, int(oldest/time.Minute))
	case paused != "":
		c.State, c.Message = StateWarn, fmt.Sprintf("队列 %s 已暂停", paused)
	case oldest >= queueWarnLatency:
		c.State, c.Message = StateWarn, fmt.Sprintf("队列 %s 最老一条任务已等 %d 分钟", oldestQueue, int(oldest/time.Minute))
	case retry > 0:
		c.State, c.Message = StateWarn, fmt.Sprintf("%d 个任务在等重试", retry)
	case failed > 0:
		c.State, c.Message = StateWarn, fmt.Sprintf("今天（UTC）有 %d 次任务失败", failed)
	}
	return c
}

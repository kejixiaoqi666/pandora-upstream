package service

import (
	"context"
	"testing"
	"time"

	"github.com/hibiken/asynq"
)

// 补派任务按载荷去重（asynq.Unique），不用固定 TaskID（见 kick 的注释和 kick_redis_test.go）。
func TestKickUsesUniqueNotFixedTaskID(t *testing.T) {
	q := &fakeQueue{}
	s := &Service{queue: q}

	s.kick(context.Background())

	if len(q.opts) != 1 || len(q.tasks) != 1 {
		t.Fatalf("期望入队 1 次，实际 %d 次", len(q.opts))
	}
	if q.tasks[0].Type() != TaskDispatch {
		t.Errorf("任务类型 = %q，期望 %q", q.tasks[0].Type(), TaskDispatch)
	}
	var unique bool
	for _, o := range q.opts[0] {
		switch o.Type() {
		case asynq.TaskIDOpt:
			t.Errorf("补派任务不能用固定 TaskID：失败进归档后它会被永久占住")
		case asynq.UniqueOpt:
			unique = true
			if got, _ := o.Value().(time.Duration); got != DispatchTimeout {
				t.Errorf("去重锁时长 = %v，期望 %v", got, DispatchTimeout)
			}
		}
	}
	if !unique {
		t.Error("补派任务应带 asynq.Unique 去重")
	}
}

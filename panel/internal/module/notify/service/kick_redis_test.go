package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
)

// 线上 11-04 起补派任务一直入不了队：旧版用固定 TaskID，那天派发任务超时（240 秒）进了 asynq 归档，
// 归档的任务仍占着这个 TaskID，之后每次 kick 都撞 ErrTaskIDConflict 被当成「已在排队」悄悄丢掉，
// 所有邮件只能等每 30 秒的周期任务（验证码也要等 15 到 60 秒）。这里复现那个状态，kick 必须照样入队。
func TestKickEnqueuesAfterStaleArchivedKickTask(t *testing.T) {
	mr := miniredis.RunT(t)
	opt := asynq.RedisClientOpt{Addr: mr.Addr()}
	client := asynq.NewClient(opt)
	defer client.Close()
	insp := asynq.NewInspector(opt)
	defer insp.Close()
	ctx := context.Background()

	const staleID = TaskDispatch + ":kick"
	if _, err := client.EnqueueContext(ctx, asynq.NewTask(TaskDispatch, nil),
		asynq.TaskID(staleID), asynq.Queue("default"), asynq.MaxRetry(0)); err != nil {
		t.Fatalf("造旧任务: %v", err)
	}
	if err := insp.ArchiveTask("default", staleID); err != nil {
		t.Fatalf("归档旧任务: %v", err)
	}

	s := &Service{queue: client}
	s.kick(ctx)

	pending, err := insp.ListPendingTasks("default")
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Type != TaskDispatch {
		t.Fatalf("归档过旧补派任务后 kick 应入队 1 个 %s，实际排队 %d 个", TaskDispatch, len(pending))
	}

	// 已有一个在排队：再 kick 不重复入队
	s.kick(ctx)
	if pending, _ = insp.ListPendingTasks("default"); len(pending) != 1 {
		t.Fatalf("已有排队的补派任务时不应再入队，实际排队 %d 个", len(pending))
	}
}

// 补派任务万一超时进了归档，去重锁只占 DispatchTimeout：过了这段时间下一次 kick 照常入队，不会像固定 TaskID 那样永久卡死。
func TestKickLockExpiresAfterFailedKickTask(t *testing.T) {
	mr := miniredis.RunT(t)
	opt := asynq.RedisClientOpt{Addr: mr.Addr()}
	client := asynq.NewClient(opt)
	defer client.Close()
	insp := asynq.NewInspector(opt)
	defer insp.Close()
	ctx := context.Background()

	s := &Service{queue: client}
	s.kick(ctx)
	pending, err := insp.ListPendingTasks("default")
	if err != nil || len(pending) != 1 {
		t.Fatalf("第一次 kick 应入队 1 个，实际 %d 个（%v）", len(pending), err)
	}
	// 模拟这个任务超时失败：进归档，去重锁没人释放
	if err := insp.ArchiveTask("default", pending[0].ID); err != nil {
		t.Fatal(err)
	}
	s.kick(ctx)
	if pending, _ = insp.ListPendingTasks("default"); len(pending) != 0 {
		t.Fatalf("锁未到期时 kick 应被去重，实际排队 %d 个", len(pending))
	}

	mr.FastForward(DispatchTimeout + time.Second)
	s.kick(ctx)
	if pending, _ = insp.ListPendingTasks("default"); len(pending) != 1 {
		t.Fatalf("锁到期后 kick 应重新入队，实际排队 %d 个", len(pending))
	}
}

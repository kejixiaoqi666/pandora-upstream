package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/hibiken/asynq"
	"go.uber.org/zap"
)

func TestObserverRecordsSuccessFailure(t *testing.T) {
	o := NewObserver()
	task := asynq.NewTask("demo:run", []byte(`{}`))
	if err := o.Middleware(asynq.HandlerFunc(func(context.Context, *asynq.Task) error { return nil })).ProcessTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	want := errors.New("fail")
	if err := o.Middleware(asynq.HandlerFunc(func(context.Context, *asynq.Task) error { return want })).ProcessTask(context.Background(), task); err != want {
		t.Fatal("观测改变了错误")
	}
	snap := o.Snapshot(time.Now())
	got := snap.Tasks["demo:run"]
	if got.Count != 2 || got.Failed != 1 || got.MaxMS < 0 {
		t.Fatalf("%+v", got)
	}
	snap.Tasks["demo:run"] = TaskTiming{}
	if o.Snapshot(time.Now()).Tasks["demo:run"].Count != 2 {
		t.Fatal("快照暴露共享 map")
	}
	o.record("demo:retry", time.Millisecond, true, true)
	if o.Snapshot(time.Now()).Tasks["demo:retry"].Retried != 1 {
		t.Fatal("未记录重试执行")
	}
}

func TestObserverSnapshotTTL(t *testing.T) {
	mr, rdb := testkit.Redis(t)
	o := NewObserver()
	o.record("demo:run", time.Millisecond, false, false)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); o.Run(ctx, rdb, "test-host", 123, zap.NewNop()) }()
	key := WorkerDiagnosticsKey("test-host", 123)
	deadline := time.Now().Add(2 * time.Second)
	for !mr.Exists(key) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	raw, err := rdb.Get(context.Background(), key).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	var snap WorkerSnapshot
	if err = json.Unmarshal(raw, &snap); err != nil || snap.Tasks["demo:run"].Count != 1 {
		t.Fatalf("%s %v", raw, err)
	}
	mr.FastForward(46 * time.Second)
	if mr.Exists(key) {
		t.Fatal("退出进程的快照不应无限保留")
	}
}

func TestObserverPanicStillPropagates(t *testing.T) {
	o := NewObserver()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panic 被观测吞掉")
			}
		}()
		_ = o.Middleware(asynq.HandlerFunc(func(context.Context, *asynq.Task) error { panic("test") })).ProcessTask(context.Background(), asynq.NewTask("demo:panic", nil))
	}()
	if v := o.Snapshot(time.Now()).Tasks["demo:panic"]; v.Count != 1 || v.Failed != 1 {
		t.Fatalf("panic 不能记为成功：%+v", v)
	}
}

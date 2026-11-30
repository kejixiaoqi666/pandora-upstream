package app

import (
	"context"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	"go.uber.org/zap"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/hibiken/asynq"
)

func TestWorkerDiagnosticsNoWorkers(t *testing.T) {
	mr, rdb := testkit.Redis(t)
	in := asynq.NewInspector(asynq.RedisClientOpt{Addr: mr.Addr()})
	defer in.Close()
	rows, err := (reportQueues{in: in, rdb: rdb}).WorkerDiagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) < 2 || rows[0].State != "unknown" || rows[0].Value != "0/0" {
		t.Fatalf("没有 worker 不应显示全正常：%+v", rows)
	}
	if rows[len(rows)-1].State != "unknown" {
		t.Fatal("没有调度条目不应填正常 0")
	}
}

func TestWorkerDiagnosticsLiveWorker(t *testing.T) {
	mr, rdb := testkit.Redis(t)
	opt := asynq.RedisClientOpt{Addr: mr.Addr()}
	in := asynq.NewInspector(opt)
	defer in.Close()
	observer := jobs.NewObserver()
	done := make(chan struct{})
	mux := asynq.NewServeMux()
	mux.Use(observer.Middleware)
	mux.HandleFunc("diagnostics:test", func(context.Context, *asynq.Task) error { close(done); return nil })
	srv := asynq.NewServer(opt, asynq.Config{Concurrency: 1, TaskCheckInterval: 10 * time.Millisecond, ShutdownTimeout: time.Second, Logger: jobs.ZapLogger{SugaredLogger: zap.NewNop().Sugar()}})
	if err := srv.Start(mux); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown()
	cli := asynq.NewClient(opt)
	defer cli.Close()
	if _, err := cli.Enqueue(asynq.NewTask("diagnostics:test", nil)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("测试任务没有执行")
	}
	// handler 的业务 done 先于中间件记录，等快照真的有一次完成。
	deadline := time.Now().Add(2 * time.Second)
	for observer.Snapshot(time.Now()).Tasks["diagnostics:test"].Count == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	host, _ := os.Hostname()
	ctx, cancel := context.WithCancel(context.Background())
	flushed := make(chan struct{})
	go func() { defer close(flushed); observer.Run(ctx, rdb, host, os.Getpid(), zap.NewNop()) }()
	defer func() { cancel(); <-flushed }()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := (reportQueues{in: in, rdb: rdb}).WorkerDiagnostics(ctx)
		if err == nil {
			for _, f := range rows {
				if f.Key == "task:diagnostics:test" && f.State == "ok" && strings.Contains(f.Value, "执行 1 次") {
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("真实 asynq worker 的进程快照未被诊断读取")
}

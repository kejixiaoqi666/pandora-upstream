package task

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
)

// fakeSvc 只脚本化保留期清理：failTable 那张表返回 err，fullTable 那张表每批都删满，其余删 0。
type fakeSvc struct {
	calls     map[string]int
	failTable string
	err       error
	fullTable string
	onPurge   func()
}

func (f *fakeSvc) PurgeRetention(_ context.Context, table string, _ time.Time, batch int) (int64, error) {
	f.calls[table]++
	if f.onPurge != nil {
		f.onPurge()
	}
	if table == f.failTable {
		return 0, f.err
	}
	if table == f.fullTable {
		return int64(batch), nil
	}
	return 0, nil
}

func (f *fakeSvc) PackOld(context.Context, time.Time) (service.PackResult, error) {
	return service.PackResult{}, nil
}

func (f *fakeSvc) RefreshSites(context.Context, time.Time) error { return nil }

func (f *fakeSvc) EvaluateHealth(context.Context) (service.HealthResult, error) {
	return service.HealthResult{}, nil
}

// 一张表出错不挡后面的表：接着清、照样记删到上限（积压告警靠它），最后把错误一起返回（与 node 的 retention:node 同口径）。
func TestRetentionContinuesAfterTableError(t *testing.T) {
	sentinel := errors.New("db down")
	tables := service.RetentionTables
	fs := &fakeSvc{calls: map[string]int{}, failTable: tables[0], err: sentinel, fullTable: tables[len(tables)-1]}
	mod := New(fs)
	mod.now = func() time.Time { return time.Unix(0, 0) }
	mr := miniredis.RunT(t)
	h := jobs.BacklogMiddleware(redis.NewClient(&redis.Options{Addr: mr.Addr()}), nil, nil)(asynq.HandlerFunc(mod.retention))

	err := h.ProcessTask(context.Background(), asynq.NewTask(TypeRetention, nil))
	if !errors.Is(err, sentinel) {
		t.Fatalf("应返回第一张表的错误：%v", err)
	}
	for _, table := range tables {
		if fs.calls[table] == 0 {
			t.Fatalf("第一张表出错后 %s 没清：%v", table, fs.calls)
		}
	}
	if got := fs.calls[fs.fullTable]; got != maxBatches {
		t.Fatalf("%s 应清满 %d 批，清了 %d 批", fs.fullTable, maxBatches, got)
	}
	if len(mr.Keys()) == 0 {
		t.Fatal("最后一张表删到上限，应记一笔积压")
	}
}

// ctx 取消或到期就停，不再清后面的表。
func TestRetentionStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fs := &fakeSvc{calls: map[string]int{}, failTable: service.RetentionTables[0], err: context.Canceled, onPurge: cancel}
	mod := New(fs)
	mod.now = func() time.Time { return time.Unix(0, 0) }

	if err := mod.retention(ctx, asynq.NewTask(TypeRetention, nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回取消：%v", err)
	}
	if len(fs.calls) != 1 {
		t.Fatalf("取消后不该再清别的表：%v", fs.calls)
	}
}

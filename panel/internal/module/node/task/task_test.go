package task

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
)

type purgeCall struct {
	table string
	batch int
}

type fakeSvc struct {
	calls []purgeCall

	// returns 按调用顺序脚本化返回值；超出长度则返回 0。
	returns  []int64
	purgeErr error
	// failTable 非空时 purgeErr 只给这张表；onPurge 每次清理调用前执行（测试取消 ctx 用）
	failTable string
	onPurge   func()

	rechecks   int
	recheckErr error

	resets   int
	resetRet int
	resetErr error

	echPurges   int
	echPurgeRet int64
	echPurgeErr error

	watches  int
	watchRet int
	watchErr error

	intelRefreshes int
	intelErr       error

	listRefreshes int
	listsErr      error
	greyRefreshes int
	greyErr       error

	compactRuns int
	compactErr  error
}

func (f *fakeSvc) CompactHistory(_ context.Context) (service.CompactResult, error) {
	f.compactRuns++
	return service.CompactResult{MetricsThinned: 5}, f.compactErr
}

func (f *fakeSvc) ProbeRouteExits(context.Context) error { return nil }

func (f *fakeSvc) RefreshIPLists(_ context.Context) (int, error) {
	f.listRefreshes++
	return 0, f.listsErr
}

func (f *fakeSvc) RefreshGeoSite(context.Context) (bool, error) { return false, nil }

func (f *fakeSvc) RefreshGreyLists(_ context.Context) (int, error) {
	f.greyRefreshes++
	return 0, f.greyErr
}

func (f *fakeSvc) RefreshIPIntel(_ context.Context) (bool, error) {
	f.intelRefreshes++
	return f.intelErr == nil, f.intelErr
}

func (f *fakeSvc) PurgeRetention(_ context.Context, table string, now time.Time, batch int) (int64, error) {
	f.calls = append(f.calls, purgeCall{table: table, batch: batch})
	if f.onPurge != nil {
		f.onPurge()
	}
	if f.purgeErr != nil && (f.failTable == "" || f.failTable == table) {
		return 0, f.purgeErr
	}
	i := len(f.calls) - 1
	if i < len(f.returns) {
		return f.returns[i], nil
	}
	return 0, nil
}

func (f *fakeSvc) RecheckStrictDevices(_ context.Context) error {
	f.rechecks++
	return f.recheckErr
}

func (f *fakeSvc) ResetDueNodeTraffic(_ context.Context) (int, error) {
	f.resets++
	if f.resetErr != nil {
		return 0, f.resetErr
	}
	return f.resetRet, nil
}

func (f *fakeSvc) PurgeRetiredECHKeys(_ context.Context) (int64, error) {
	f.echPurges++
	if f.echPurgeErr != nil {
		return 0, f.echPurgeErr
	}
	return f.echPurgeRet, nil
}

func (f *fakeSvc) WatchUpgrades(_ context.Context) (int, error) {
	f.watches++
	if f.watchErr != nil {
		return 0, f.watchErr
	}
	return f.watchRet, nil
}

func optsOf(p []asynq.Option) (queue string, retry int, unique, timeout time.Duration) {
	retry = -1
	for _, o := range p {
		switch o.Type() {
		case asynq.QueueOpt:
			queue = o.Value().(string)
		case asynq.MaxRetryOpt:
			retry = o.Value().(int)
		case asynq.UniqueOpt:
			unique = o.Value().(time.Duration)
		case asynq.TimeoutOpt:
			timeout = o.Value().(time.Duration)
		}
	}
	return
}

func TestPeriodicSchedule(t *testing.T) {
	ps := New(&fakeSvc{}).Periodic()
	// 独立节点授权到期（node:grant_expire）2026-11-12 随授权迁到 subscription 的任务；节点防御的五个 2026-11-12 随防御迁到 security 的任务
	if len(ps) != 10 {
		t.Fatalf("periodic: got %d want 10", len(ps))
	}
	// 解锁出口探测每分钟一次（连续 3 次失败才判故障，故障约 3 分钟内生效）
	if i := slices.IndexFunc(ps, func(p jobs.Periodic) bool { return p.Type == TypeRouteExitProbe }); i < 0 || ps[i].Cronspec != "@every 1m" {
		t.Fatalf("route exit probe periodic missing or wrong: %d", i)
	}
	e := ps[0]
	if e.Type != TypeRetention || e.Cronspec != "44 3 * * *" {
		t.Fatalf("retention periodic = %+v", e)
	}
	queue, retry, unique, timeout := optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 23*time.Hour || timeout != 10*time.Minute {
		t.Fatalf("retention opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}

	e = ps[1]
	if e.Type != TypeDevicesStrict || e.Cronspec != "@every 1m" {
		t.Fatalf("devices strict periodic = %+v", e)
	}
	queue, retry, unique, timeout = optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 50*time.Second || timeout != 30*time.Second {
		t.Fatalf("devices strict opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	if unique >= time.Minute {
		t.Fatalf("unique %v should be < 1m", unique)
	}

	e = ps[2]
	if e.Type != TypeTrafficReset || e.Cronspec != "@every 5m" {
		t.Fatalf("traffic reset periodic = %+v", e)
	}
	queue, retry, unique, timeout = optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 4*time.Minute || timeout != 1*time.Minute {
		t.Fatalf("traffic reset opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	if unique >= 5*time.Minute {
		t.Fatalf("unique %v should be < 5m", unique)
	}

	e = ps[3]
	if e.Type != TypeECHPurge || e.Cronspec != "@every 1h" {
		t.Fatalf("ech purge periodic = %+v", e)
	}
	queue, retry, unique, timeout = optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 50*time.Minute || timeout != 1*time.Minute {
		t.Fatalf("ech purge opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}

	e = ps[4]
	if e.Type != TypeUpgradeWatch || e.Cronspec != "@every 1m" {
		t.Fatalf("upgrade watch periodic = %+v", e)
	}
	queue, retry, unique, timeout = optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 50*time.Second || timeout != 30*time.Second {
		t.Fatalf("upgrade watch opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}

	e = ps[5]
	if e.Type != TypeIPIntelRefresh || e.Cronspec != "@every 1h" {
		t.Fatalf("ip intel refresh periodic = %+v", e)
	}
	queue, retry, unique, timeout = optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 50*time.Minute || timeout != 5*time.Minute {
		t.Fatalf("ip intel refresh opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	if unique >= time.Hour {
		t.Fatalf("unique %v should be < 1h", unique)
	}
}

func TestIPIntelRefreshCallsServiceAndWrapsError(t *testing.T) {
	fp := &fakeSvc{}
	mod := New(fp)
	if err := mod.ipIntelRefresh(context.Background(), asynq.NewTask(TypeIPIntelRefresh, nil)); err != nil || fp.intelRefreshes != 1 {
		t.Fatalf("refresh: err=%v calls=%d", err, fp.intelRefreshes)
	}
	sentinel := errors.New("source down")
	fp = &fakeSvc{intelErr: sentinel}
	err := New(fp).ipIntelRefresh(context.Background(), asynq.NewTask(TypeIPIntelRefresh, nil))
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
}

func TestIPListsRefreshScheduleAndWrapsError(t *testing.T) {
	var e *jobs.Periodic
	ps := New(&fakeSvc{}).Periodic()
	for i := range ps {
		if ps[i].Type == TypeIPListsRefresh {
			e = &ps[i]
		}
	}
	if e == nil || e.Cronspec != "@every 6h" {
		t.Fatalf("ip lists refresh periodic = %+v", e)
	}
	queue, retry, unique, timeout := optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 5*time.Hour || timeout != 5*time.Minute {
		t.Fatalf("ip lists refresh opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	fp := &fakeSvc{}
	if err := New(fp).ipListsRefresh(context.Background(), asynq.NewTask(TypeIPListsRefresh, nil)); err != nil || fp.listRefreshes != 1 || fp.greyRefreshes != 1 {
		t.Fatalf("refresh: err=%v base=%d grey=%d", err, fp.listRefreshes, fp.greyRefreshes)
	}
	// 基础名单失败不耽误灰名单，反过来也一样；错误都带出来。
	sentinel := errors.New("tor list down")
	fp = &fakeSvc{listsErr: sentinel}
	err := New(fp).ipListsRefresh(context.Background(), asynq.NewTask(TypeIPListsRefresh, nil))
	if !errors.Is(err, sentinel) || fp.greyRefreshes != 1 {
		t.Fatalf("base down: err=%v grey=%d", err, fp.greyRefreshes)
	}
	greyDown := errors.New("grey list down")
	if err := New(&fakeSvc{greyErr: greyDown}).ipListsRefresh(context.Background(), asynq.NewTask(TypeIPListsRefresh, nil)); !errors.Is(err, greyDown) {
		t.Fatalf("grey down: %v", err)
	}
}

func TestRetentionVisitsAllTablesInOrder(t *testing.T) {
	fp := &fakeSvc{returns: make([]int64, len(service.RetentionTables))}
	mod := New(fp)
	mod.now = func() time.Time { return time.Date(2026, 3, 1, 3, 41, 0, 0, time.UTC) }

	if err := mod.retention(context.Background(), asynq.NewTask(TypeRetention, nil)); err != nil {
		t.Fatalf("retention: %v", err)
	}
	if len(fp.calls) != len(service.RetentionTables) {
		t.Fatalf("calls=%d want %d", len(fp.calls), len(service.RetentionTables))
	}
	for i, table := range service.RetentionTables {
		if fp.calls[i].table != table {
			t.Fatalf("call %d table=%q want %q", i, fp.calls[i].table, table)
		}
		if fp.calls[i].batch != purgeBatch {
			t.Fatalf("call %d batch=%d want %d", i, fp.calls[i].batch, purgeBatch)
		}
	}
}

func TestRetentionBatchesUntilPartial(t *testing.T) {
	// 第一张表两批满额，第三批不足；其余表各一批。
	returns := []int64{int64(purgeBatch), int64(purgeBatch), 3}
	for i := 3; i < len(service.RetentionTables); i++ {
		returns = append(returns, 0)
	}
	fp := &fakeSvc{returns: returns}
	mod := New(fp)
	mod.now = func() time.Time { return time.Unix(0, 0) }

	if err := mod.retention(context.Background(), asynq.NewTask(TypeRetention, nil)); err != nil {
		t.Fatalf("retention: %v", err)
	}
	if len(fp.calls) != len(service.RetentionTables)+2 {
		t.Fatalf("calls=%d want %d", len(fp.calls), len(service.RetentionTables)+2)
	}
	for i := 0; i < 3; i++ {
		if fp.calls[i].table != service.RetentionTables[0] {
			t.Fatalf("batch %d table=%q", i, fp.calls[i].table)
		}
	}
	if fp.calls[3].table != service.RetentionTables[1] {
		t.Fatalf("fourth call table=%q want %q", fp.calls[3].table, service.RetentionTables[1])
	}
}

// 一张表出错不挡后面的表：接着清、照样记删到上限（积压告警靠它），最后把错误一起返回（B1f 审查第 3 条）。
func TestRetentionContinuesAfterTableError(t *testing.T) {
	sentinel := errors.New("db down")
	returns := []int64{0} // 第一张表出错（这一项不用）
	for range maxBatches {
		returns = append(returns, int64(purgeBatch)) // 第二张表每批都满：删到上限
	}
	fp := &fakeSvc{purgeErr: sentinel, failTable: service.RetentionTables[0], returns: returns}
	mod := New(fp)
	mod.now = func() time.Time { return time.Unix(0, 0) }
	mr := miniredis.RunT(t)
	h := jobs.BacklogMiddleware(redis.NewClient(&redis.Options{Addr: mr.Addr()}), nil, nil)(asynq.HandlerFunc(mod.retention))

	err := h.ProcessTask(context.Background(), asynq.NewTask(TypeRetention, nil))
	if !errors.Is(err, sentinel) {
		t.Fatalf("应返回第一张表的错误：%v", err)
	}
	visited := map[string]int{}
	for _, c := range fp.calls {
		visited[c.table]++
	}
	for _, table := range service.RetentionTables {
		if visited[table] == 0 {
			t.Fatalf("第一张表出错后 %s 没清：%v", table, visited)
		}
	}
	if visited[service.RetentionTables[1]] != maxBatches {
		t.Fatalf("第二张表应清满 %d 批，清了 %d 批", maxBatches, visited[service.RetentionTables[1]])
	}
	if len(mr.Keys()) == 0 {
		t.Fatal("第二张表删到上限，应记一笔积压")
	}
}

// ctx 取消或到期就停，不再清后面的表。
func TestRetentionStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fp := &fakeSvc{purgeErr: context.Canceled, onPurge: cancel}
	mod := New(fp)
	mod.now = func() time.Time { return time.Unix(0, 0) }

	if err := mod.retention(ctx, asynq.NewTask(TypeRetention, nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回取消：%v", err)
	}
	if len(fp.calls) != 1 {
		t.Fatalf("取消后不该再清别的表：calls=%d", len(fp.calls))
	}
}

func TestDevicesStrictCallsService(t *testing.T) {
	fp := &fakeSvc{}
	mod := New(fp)
	if err := mod.devicesStrict(context.Background(), asynq.NewTask(TypeDevicesStrict, nil)); err != nil {
		t.Fatalf("devicesStrict: %v", err)
	}
	if fp.rechecks != 1 {
		t.Fatalf("rechecks=%d want 1", fp.rechecks)
	}
}

func TestDevicesStrictErrorWrapped(t *testing.T) {
	sentinel := errors.New("recheck failed")
	fp := &fakeSvc{recheckErr: sentinel}
	mod := New(fp)
	err := mod.devicesStrict(context.Background(), asynq.NewTask(TypeDevicesStrict, nil))
	if err == nil {
		t.Fatal("want error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
}

func TestTrafficResetCallsService(t *testing.T) {
	fp := &fakeSvc{resetRet: 5}
	mod := New(fp)
	if err := mod.trafficReset(context.Background(), asynq.NewTask(TypeTrafficReset, nil)); err != nil {
		t.Fatalf("trafficReset: %v", err)
	}
	if fp.resets != 1 {
		t.Fatalf("resets=%d want 1", fp.resets)
	}
}

func TestTrafficResetErrorWrapped(t *testing.T) {
	sentinel := errors.New("reset failed")
	fp := &fakeSvc{resetErr: sentinel}
	mod := New(fp)
	err := mod.trafficReset(context.Background(), asynq.NewTask(TypeTrafficReset, nil))
	if err == nil {
		t.Fatal("want error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
}

func TestECHPurgeCallsService(t *testing.T) {
	fp := &fakeSvc{echPurgeRet: 2}
	mod := New(fp)
	if err := mod.echPurge(context.Background(), asynq.NewTask(TypeECHPurge, nil)); err != nil {
		t.Fatalf("echPurge: %v", err)
	}
	if fp.echPurges != 1 {
		t.Fatalf("echPurges=%d want 1", fp.echPurges)
	}
}

func TestECHPurgeErrorWrapped(t *testing.T) {
	sentinel := errors.New("purge failed")
	fp := &fakeSvc{echPurgeErr: sentinel}
	mod := New(fp)
	err := mod.echPurge(context.Background(), asynq.NewTask(TypeECHPurge, nil))
	if err == nil {
		t.Fatal("want error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
}

func TestUpgradeWatchCallsService(t *testing.T) {
	fp := &fakeSvc{watchRet: 3}
	mod := New(fp)
	if err := mod.upgradeWatch(context.Background(), asynq.NewTask(TypeUpgradeWatch, nil)); err != nil {
		t.Fatalf("upgradeWatch: %v", err)
	}
	if fp.watches != 1 {
		t.Fatalf("watches=%d want 1", fp.watches)
	}
}

func TestUpgradeWatchErrorWrapped(t *testing.T) {
	sentinel := errors.New("watch failed")
	fp := &fakeSvc{watchErr: sentinel}
	mod := New(fp)
	err := mod.upgradeWatch(context.Background(), asynq.NewTask(TypeUpgradeWatch, nil))
	if err == nil {
		t.Fatal("want error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
}

func TestCompactScheduleAndWrapsError(t *testing.T) {
	var e *jobs.Periodic
	ps := New(&fakeSvc{}).Periodic()
	for i := range ps {
		if ps[i].Type == TypeCompact {
			e = &ps[i]
		}
	}
	if e == nil || e.Cronspec != "14 4 * * *" {
		t.Fatalf("compact periodic = %+v", e)
	}
	queue, retry, unique, timeout := optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 23*time.Hour || timeout != 10*time.Minute {
		t.Fatalf("compact opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	fp := &fakeSvc{}
	if err := New(fp).compact(context.Background(), asynq.NewTask(TypeCompact, nil)); err != nil || fp.compactRuns != 1 {
		t.Fatalf("compact: err=%v runs=%d", err, fp.compactRuns)
	}
	sentinel := errors.New("db down")
	if err := New(&fakeSvc{compactErr: sentinel}).compact(context.Background(), asynq.NewTask(TypeCompact, nil)); !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
	mux := asynq.NewServeMux()
	New(&fakeSvc{}).Register(mux)
	if _, pattern := mux.Handler(asynq.NewTask(TypeCompact, nil)); pattern != TypeCompact {
		t.Fatalf("没注册到 mux：%q", pattern)
	}
}

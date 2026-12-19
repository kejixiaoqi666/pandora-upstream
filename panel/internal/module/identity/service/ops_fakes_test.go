package service

import (
	"context"
	"testing"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/shopspring/decimal"
)

// fakeOpsSubs 是 OpsSubscriptions 的测试替身。
type fakeOpsSubs struct {
	ids         []uuid.UUID
	exclude     bool
	lastFilter  SubFilter
	filterCalls int
	current     map[uuid.UUID]CurrentSub
	fetches     []FetchRecord
	lastFetch   FetchQuery
	fetchCalls  int
	userFetches []FetchRecord
	historyArgs []any
	historyErr  error
	sources     int
	admin       map[uuid.UUID]AdminUserSubs
	adminCalls  int
	adminIDs    [][]uuid.UUID
	nodeUIDs    map[uuid.UUID][]int64
	trials      []uuid.UUID
	trafficIDs  []uuid.UUID
	lastTraffic TrafficFilter
	trafficUsed map[uuid.UUID]int64
	online      map[uuid.UUID]int
	onlineErr   error
	holdings    map[uuid.UUID]PurgeHoldings
	tokenOwners map[string]uuid.UUID
	tokenCalls  []string
}

var _ OpsSubscriptions = (*fakeOpsSubs)(nil)

func (f *fakeOpsSubs) PurgeHoldings(_ context.Context, id uuid.UUID) (PurgeHoldings, error) {
	return f.holdings[id], nil
}

func (f *fakeOpsSubs) UserIDBySubToken(_ context.Context, q string) (uuid.UUID, bool, error) {
	f.tokenCalls = append(f.tokenCalls, q)
	id, ok := f.tokenOwners[q]
	return id, ok, nil
}

func (f *fakeOpsSubs) UserIDsBySubFilter(_ context.Context, sf SubFilter) ([]uuid.UUID, bool, error) {
	f.filterCalls++
	f.lastFilter = sf
	return f.ids, f.exclude, nil
}

func (f *fakeOpsSubs) UserIDsByTraffic(_ context.Context, tf TrafficFilter) ([]uuid.UUID, error) {
	f.lastTraffic = tf
	return f.trafficIDs, nil
}

func (f *fakeOpsSubs) TrafficUsed(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]int64, error) {
	out := make(map[uuid.UUID]int64)
	for _, id := range ids {
		if n, ok := f.trafficUsed[id]; ok {
			out[id] = n
		}
	}
	return out, nil
}

func (f *fakeOpsSubs) OnlineDevices(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]int, error) {
	if f.onlineErr != nil {
		return nil, f.onlineErr
	}
	out := make(map[uuid.UUID]int)
	for _, id := range ids {
		if n, ok := f.online[id]; ok {
			out[id] = n
		}
	}
	return out, nil
}

func (f *fakeOpsSubs) TrialUserIDs(context.Context) ([]uuid.UUID, error) { return f.trials, nil }

func (f *fakeOpsSubs) CurrentSubs(_ context.Context, userIDs []uuid.UUID) (map[uuid.UUID]CurrentSub, error) {
	out := make(map[uuid.UUID]CurrentSub)
	for _, id := range userIDs {
		if cs, ok := f.current[id]; ok {
			out[id] = cs
		}
	}
	return out, nil
}

func (f *fakeOpsSubs) Fetches(_ context.Context, q FetchQuery) ([]FetchRecord, error) {
	f.fetchCalls++
	f.lastFetch = q
	return f.fetches, nil
}

func (f *fakeOpsSubs) UserFetches(_ context.Context, _ uuid.UUID) ([]FetchRecord, int, error) {
	return f.userFetches, f.sources, nil
}

func (f *fakeOpsSubs) UserFetchHistory(_ context.Context, _ uuid.UUID, from, to time.Time, limit, offset int) ([]FetchRecord, int64, error) {
	f.historyArgs = []any{from, to, limit, offset}
	if f.historyErr != nil {
		return nil, 0, f.historyErr
	}
	return f.userFetches, int64(len(f.userFetches)), nil
}

func (f *fakeOpsSubs) NodeUIDsByUser(_ context.Context, id uuid.UUID) ([]int64, error) {
	return f.nodeUIDs[id], nil
}

func (f *fakeOpsSubs) AdminSubs(_ context.Context, userIDs []uuid.UUID) (map[uuid.UUID]AdminUserSubs, error) {
	f.adminCalls++
	f.adminIDs = append(f.adminIDs, userIDs)
	out := make(map[uuid.UUID]AdminUserSubs, len(userIDs))
	for _, id := range userIDs {
		if us, ok := f.admin[id]; ok {
			out[id] = us
		} else {
			out[id] = AdminUserSubs{Subscriptions: []AdminSub{}}
		}
	}
	return out, nil
}

// fakeWallets 是 OpsWallets 的测试替身。
type fakeWallets struct {
	bal   map[uuid.UUID]decimal.Decimal
	held  map[uuid.UUID]decimal.Decimal
	calls int
}

var _ OpsWallets = (*fakeWallets)(nil)

// UserIDsByBalance 与 ledger 同语义：区间含 0 时给区间外的人让调用方排除，否则给区间内的人。
func (f *fakeWallets) UserIDsByBalance(_ context.Context, lo, hi *decimal.Decimal) ([]uuid.UUID, bool, error) {
	zeroIn := (lo == nil || !lo.IsPositive()) && (hi == nil || !hi.IsNegative())
	var ids []uuid.UUID
	for id, v := range f.bal {
		in := (lo == nil || v.GreaterThanOrEqual(*lo)) && (hi == nil || v.LessThanOrEqual(*hi))
		if in != zeroIn {
			ids = append(ids, id)
		}
	}
	return ids, zeroIn, nil
}

func (f *fakeWallets) UserBalances(_ context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	f.calls++
	out := make(map[uuid.UUID]decimal.Decimal, len(userIDs))
	for _, id := range userIDs {
		if v, ok := f.bal[id]; ok {
			out[id] = v
		} else {
			out[id] = decimal.Zero
		}
	}
	return out, nil
}

func (f *fakeWallets) HeldBalances(_ context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	out := make(map[uuid.UUID]decimal.Decimal, len(userIDs))
	for _, id := range userIDs {
		out[id] = f.held[id]
	}
	return out, nil
}

// fakeTelegram 是 OpsTelegram 的测试替身。
type fakeTelegram struct {
	refs  map[uuid.UUID]*TelegramRef
	calls int
}

var _ OpsTelegram = (*fakeTelegram)(nil)

func (f *fakeTelegram) AdminTelegramBinding(_ context.Context, userID uuid.UUID) (*TelegramRef, error) {
	f.calls++
	return f.refs[userID], nil
}

// fakeGroupUsage 是 OpsGroupUsage 的测试替身。
type fakeGroupUsage struct {
	usage map[uuid.UUID]GroupUsage
	calls int
}

var _ OpsGroupUsage = (*fakeGroupUsage)(nil)

func (f *fakeGroupUsage) GroupUsage(_ context.Context) (map[uuid.UUID]GroupUsage, error) {
	f.calls++
	return f.usage, nil
}

// fakeOpsDefense 是 OpsDefense 的测试替身：记录被问过哪些 IP，回固定视图。
type fakeOpsDefense struct {
	view  DefenseView
	err   error
	calls int
	asked [][]string
}

var _ OpsDefense = (*fakeOpsDefense)(nil)

func (f *fakeOpsDefense) UserDefense(_ context.Context, ips []string) (DefenseView, error) {
	f.calls++
	f.asked = append(f.asked, append([]string(nil), ips...))
	return f.view, f.err
}

// opsFakes 汇总后台列表/详情用到的假端口。
type opsFakes struct {
	subs     *fakeOpsSubs
	orders   *fakeExportOpsOrders
	wallets  *fakeWallets
	telegram *fakeTelegram
	groups   *fakeGroupUsage
}

// fakeJobQueue 记录入队调用，不真实入队。
type fakeJobQueue struct {
	types []string
	opts  []int
}

func (q *fakeJobQueue) EnqueueContext(_ context.Context, task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error) {
	q.types = append(q.types, task.Type())
	q.opts = append(q.opts, len(opts))
	return &asynq.TaskInfo{}, nil
}

// writeEvent 以用户端用户身份写一条带来源 IP 的审计。
func writeEvent(t *testing.T, e *env, ctx context.Context, user uuid.UUID, ip, action string) {
	t.Helper()
	op := e.svc.ops.(*auditsvc.Service)
	uctx := asUser(reqmeta.With(ctx, reqmeta.Meta{IP: ip, UserAgent: "ua-test/1"}), user)
	if err := op.Write(uctx, auditsvc.Event{Action: action}); err != nil {
		t.Fatal(err)
	}
}

// adminEnv 在 newEnv 上挂齐五个假端口。
func adminEnv(t *testing.T) (*env, context.Context, *opsFakes) {
	e, ctx := newEnv(t)
	f := &opsFakes{
		subs:     &fakeOpsSubs{current: map[uuid.UUID]CurrentSub{}, admin: map[uuid.UUID]AdminUserSubs{}},
		orders:   &fakeExportOpsOrders{},
		wallets:  &fakeWallets{bal: map[uuid.UUID]decimal.Decimal{}},
		telegram: &fakeTelegram{refs: map[uuid.UUID]*TelegramRef{}},
		groups:   &fakeGroupUsage{usage: map[uuid.UUID]GroupUsage{}},
	}
	e.svc.UseOpsSubscriptions(f.subs)
	e.svc.UseOpsOrders(f.orders)
	e.svc.UseOpsWallets(f.wallets)
	e.svc.UseOpsTelegram(f.telegram)
	e.svc.UseOpsGroupUsage(f.groups)
	return e, ctx, f
}

// opsEnv 在 newEnv 上挂假订阅端口与假订单统计端口（无订单），并装上 wallets、telegram、groups 以免 ListUsers 缺端口报错。
func opsEnv(t *testing.T) (*env, context.Context, *fakeOpsSubs) {
	e, ctx := newEnv(t)
	fs := &fakeOpsSubs{current: map[uuid.UUID]CurrentSub{}, admin: map[uuid.UUID]AdminUserSubs{}}
	e.svc.UseOpsSubscriptions(fs)
	e.svc.UseOpsOrders(&fakeExportOpsOrders{})
	e.svc.UseOpsWallets(&fakeWallets{bal: map[uuid.UUID]decimal.Decimal{}})
	e.svc.UseOpsTelegram(&fakeTelegram{refs: map[uuid.UUID]*TelegramRef{}})
	e.svc.UseOpsGroupUsage(&fakeGroupUsage{usage: map[uuid.UUID]GroupUsage{}})
	return e, ctx, fs
}

func fieldsOf(err error) map[string]string {
	if err == nil {
		return nil
	}
	return errs.As(err).Fields
}

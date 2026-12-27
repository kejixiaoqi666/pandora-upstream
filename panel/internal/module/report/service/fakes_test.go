package service

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	commissionsvc "github.com/aegispanel/aegis/internal/module/commission/service"
	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/report/model"
	"github.com/aegispanel/aegis/internal/module/report/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	supportsvc "github.com/aegispanel/aegis/internal/module/support/service"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/integrity"
)

// 本文件是 service 单测共用的假实现：fakeStore（本模块 repo）、fakeTx、fakeAudit、fakePorts（全部属主模块端口）。
// 各用例只改自己关心的字段；errFor 里登记的方法名会返回 errBoom。

var errBoom = errors.New("boom")

// testNow 是单测的固定时钟：上海 2026-03-10 10:30（UTC 02:30）。
var testNow = time.Date(2026, 3, 10, 2, 30, 0, 0, time.UTC)

// ---------------------------------------------------------------------------
// fakeStore
// ---------------------------------------------------------------------------

type fakeStore struct {
	adjustments []model.Adjustment // 插入顺序
	activity    map[string]model.ActivityDaily
	locked      []uuid.UUID
	upserts     [][]model.ActivityDaily
	purgeCalls  []string
	purgeLeft   int // PurgeActivity 还能删的行数（每次至多 batch）
	dbStats     repo.DatabaseStatsRow
	integrity   map[string]model.IntegrityCheck // integrity_checks，按代号
	errFor      map[string]error
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		activity:  map[string]model.ActivityDaily{},
		integrity: map[string]model.IntegrityCheck{},
		errFor:    map[string]error{},
	}
}

func (f *fakeStore) err(name string) error { return f.errFor[name] }

func (f *fakeStore) InsertAdjustment(_ context.Context, a *model.Adjustment) error {
	if err := f.err("InsertAdjustment"); err != nil {
		return err
	}
	if a.ReversalOf != nil {
		for _, x := range f.adjustments {
			if x.ReversalOf != nil && *x.ReversalOf == *a.ReversalOf {
				return repo.ErrDuplicate
			}
		}
	}
	a.ID = uuid.New()
	a.CreatedAt = testNow
	f.adjustments = append(f.adjustments, *a)
	return nil
}

func (f *fakeStore) GetAdjustment(_ context.Context, id uuid.UUID) (model.Adjustment, bool, error) {
	if err := f.err("GetAdjustment"); err != nil {
		return model.Adjustment{}, false, err
	}
	for _, x := range f.adjustments {
		if x.ID == id {
			return x, true, nil
		}
	}
	return model.Adjustment{}, false, nil
}

func (f *fakeStore) LockAdjustment(_ context.Context, id uuid.UUID) error {
	f.locked = append(f.locked, id)
	return f.err("LockAdjustment")
}

func (f *fakeStore) HasReversal(_ context.Context, id uuid.UUID) (bool, error) {
	if err := f.err("HasReversal"); err != nil {
		return false, err
	}
	for _, x := range f.adjustments {
		if x.ReversalOf != nil && *x.ReversalOf == id {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) ListAdjustments(_ context.Context, limit int) ([]repo.AdjustmentRow, error) {
	if err := f.err("ListAdjustments"); err != nil {
		return nil, err
	}
	out := []repo.AdjustmentRow{}
	for i := len(f.adjustments) - 1; i >= 0 && len(out) < limit; i-- {
		x := f.adjustments[i]
		reversed, _ := f.HasReversal(context.Background(), x.ID)
		out = append(out, repo.AdjustmentRow{
			ID: x.ID, Amount: x.Amount, Reason: x.Reason, EffectiveOn: x.EffectiveOn,
			ReversalOf: x.ReversalOf, CreatedBy: x.CreatedBy, CreatedAt: x.CreatedAt, Reversed: reversed,
		})
	}
	return out, nil
}

func (f *fakeStore) AdjustmentSumsByDay(_ context.Context, fromDay, toDay string) ([]repo.AdjustmentDayRow, error) {
	if err := f.err("AdjustmentSumsByDay"); err != nil {
		return nil, err
	}
	sums := map[string]decimal.Decimal{}
	for _, x := range f.adjustments {
		if x.EffectiveOn < fromDay || x.EffectiveOn >= toDay {
			continue
		}
		sums[x.EffectiveOn] = sums[x.EffectiveOn].Add(x.Amount)
	}
	out := []repo.AdjustmentDayRow{}
	for day, v := range sums {
		out = append(out, repo.AdjustmentDayRow{Day: day, Amount: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, nil
}

func (f *fakeStore) AdjustmentTotals(_ context.Context) (decimal.Decimal, error) {
	if err := f.err("AdjustmentTotals"); err != nil {
		return decimal.Zero, err
	}
	total := decimal.Zero
	for _, x := range f.adjustments {
		total = total.Add(x.Amount)
	}
	return total, nil
}

func (f *fakeStore) UpsertActivity(_ context.Context, rows []model.ActivityDaily) error {
	if err := f.err("UpsertActivity"); err != nil {
		return err
	}
	f.upserts = append(f.upserts, rows)
	for _, r := range rows {
		f.activity[r.TZ+"|"+r.Day] = r
	}
	return nil
}

func (f *fakeStore) ActivityRows(_ context.Context, tz, fromDay, toDay string) ([]model.ActivityDaily, error) {
	if err := f.err("ActivityRows"); err != nil {
		return nil, err
	}
	out := []model.ActivityDaily{}
	for _, r := range f.activity {
		if r.TZ == tz && r.Day >= fromDay && r.Day < toDay {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, nil
}

func (f *fakeStore) PurgeActivity(_ context.Context, beforeDay string, batch int) (int, error) {
	f.purgeCalls = append(f.purgeCalls, beforeDay)
	if err := f.err("PurgeActivity"); err != nil {
		return 0, err
	}
	n := min(batch, f.purgeLeft)
	f.purgeLeft -= n
	return n, nil
}

func (f *fakeStore) Ping(_ context.Context) error { return f.err("Ping") }

func (f *fakeStore) TableSizes(_ context.Context) ([]repo.TableSizeRow, error) {
	return []repo.TableSizeRow{{Name: "node_metrics", Bytes: 100 << 20}}, nil
}

func (f *fakeStore) DatabaseStats(_ context.Context) (repo.DatabaseStatsRow, error) {
	if err := f.err("DatabaseStats"); err != nil {
		return repo.DatabaseStatsRow{}, err
	}
	return f.dbStats, nil
}

// ---------------------------------------------------------------------------
// fakeTx / fakeAudit
// ---------------------------------------------------------------------------

type fakeTx struct{ calls int }

func (f *fakeTx) Do(ctx context.Context, fn func(ctx context.Context) error) error {
	f.calls++
	return fn(ctx)
}

type fakeAudit struct {
	events []auditsvc.Event
	err    error
}

func (f *fakeAudit) Write(_ context.Context, e auditsvc.Event) error {
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, e)
	return nil
}

// ---------------------------------------------------------------------------
// fakePorts：一个结构体实现全部属主模块端口
// ---------------------------------------------------------------------------

type fakePorts struct {
	tz string

	userCounts identitysvc.ReportUserCounts
	emails     map[uuid.UUID]string

	subCounts    subsvc.ReportSubscriptionCounts
	owners       map[uuid.UUID]uuid.UUID
	ownerBatches []int // 每次 OwnersBySubscription 收到的 ids 个数
	activeUsers  []subsvc.ActiveUsersDay

	nodeCounts    nodesvc.ReportNodeCounts
	offline       nodesvc.OfflineNodes
	certs         nodesvc.CertAttention
	configLagging int64
	nodeLabels    map[uuid.UUID]nodesvc.NodeLabel
	nodeTraffic   []usagesvc.NodeTrafficBucket
	nodeSince     time.Time // 零值表示没有数据
	userSince     time.Time
	sitesOn       bool
	siteSince     string // 空表示没有数据
	sites         accesssvc.SiteVisits
	siteRange     [2]string // TopSites 收到的起止日期
	trafficUnit   string    // NodeTrafficBuckets 收到的单位
	trafficNode   *uuid.UUID
	subTraffic    []usagesvc.SubscriptionTraffic
	trafficCalls  [][2]time.Time // NodeTrafficBuckets / TrafficBySubscription 收到的 [from, to)

	revenueDays  []ledgersvc.RevenueDay
	revenueTotal ledgersvc.RevenueTotal
	revenueCalls [][2]time.Time
	drift        int64 // CheckDrift 的计数（checks 里登记了 CheckDrift 时以 checks 为准）

	orderCounts  ordersvc.ReportOrderCounts
	sales        ordersvc.SalesBreakdown
	lastPaid     map[uuid.UUID]decimal.Decimal
	legacyPaid   map[uuid.UUID]decimal.Decimal // 用户 id → 旧订单最近一笔
	paidBatches  []int                         // 每次 LastPaidAmounts 收到的 ids 个数
	legacyIDs    [][]uuid.UUID                 // 每次 LegacyLastPaidByUser 收到的 ids
	expiring     []subsvc.ExpiringSubscription
	pendingStale int64
	stuck        int64
	withdrawals  commissionsvc.PendingWithdrawalSum
	resellerApps int64
	tickets      supportsvc.OpenTicketStats
	topup        ordersvc.KindSales
	ticketsNew   int64
	dailyOn      bool
	daily        []notifysvc.DailyReport
	backlog      notifysvc.DeliveryBacklog
	channels     map[string]notifysvc.ChannelDeliveryCounts

	activityDays  []auditsvc.ActivityDay
	activityCalls [][2]time.Time
	actions       []auditsvc.ActivityActions

	// 数据巡检：checks 按方法名给各属主检查的结果（没登记回 0 违例）；refs 按方法名给跨模块检查的「记录 → 订单」；
	// unsettled 是 UnsettledAmong 认为没付的订单；alerts 记下收到的告警，noGroup 为真时模拟没配管理员群组
	checks         map[string]integrity.Result
	refs           map[string][]integrity.OrderRef
	unsettled      map[uuid.UUID]bool
	unsettledCalls [][]uuid.UUID
	livePlans      []subsvc.PlanLiveSubscriptions // LiveSubscriptionsByPlan 的结果
	servingNodes   map[uuid.UUID]int64            // ServingNodeCounts 的结果（没登记的套餐为 0）
	alerts         []notifysvc.IntegrityAlert
	sysAlerts      []notifysvc.SystemAlert
	resolved       [][]string
	noGroup        bool

	// 上线清单（setup.go）要看的配置读数
	setup setupFakes

	// 系统状态的业务指标与支付渠道连通（system_business.go）
	business businessFakes

	// 按来源看与续费批次（growth.go）
	growth growthFakes

	errFor map[string]error
}

func newFakePorts() *fakePorts {
	return &fakePorts{
		tz:        "Asia/Shanghai",
		emails:    map[uuid.UUID]string{},
		owners:    map[uuid.UUID]uuid.UUID{},
		channels:  map[string]notifysvc.ChannelDeliveryCounts{},
		checks:    map[string]integrity.Result{},
		refs:      map[string][]integrity.OrderRef{},
		unsettled: map[uuid.UUID]bool{},
		errFor:    map[string]error{},
	}
}

func (f *fakePorts) err(name string) error { return f.errFor[name] }

func (f *fakePorts) Site(context.Context) (settingssvc.Site, error) {
	return settingssvc.Site{Timezone: f.tz, Name: f.setup.siteName, URL: f.setup.siteURL}, f.err("Site")
}

func (f *fakePorts) ReportUserCounts(context.Context, time.Time, time.Time) (identitysvc.ReportUserCounts, error) {
	return f.userCounts, f.err("ReportUserCounts")
}

func (f *fakePorts) Emails(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	if err := f.err("Emails"); err != nil {
		return nil, err
	}
	out := map[uuid.UUID]string{}
	for _, id := range ids {
		if e, ok := f.emails[id]; ok {
			out[id] = e
		}
	}
	return out, nil
}

func (f *fakePorts) ReportSubscriptionCounts(context.Context, time.Time, time.Time, time.Time) (subsvc.ReportSubscriptionCounts, error) {
	return f.subCounts, f.err("ReportSubscriptionCounts")
}

func (f *fakePorts) OwnersBySubscription(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	if err := f.err("OwnersBySubscription"); err != nil {
		return nil, err
	}
	f.ownerBatches = append(f.ownerBatches, len(ids))
	out := map[uuid.UUID]uuid.UUID{}
	for _, id := range ids {
		if u, ok := f.owners[id]; ok {
			out[id] = u
		}
	}
	return out, nil
}

func (f *fakePorts) ActiveUsersByDay(context.Context, time.Time, time.Time) ([]subsvc.ActiveUsersDay, error) {
	return f.activeUsers, f.err("ActiveUsersByDay")
}

func (f *fakePorts) ExpiringLive(context.Context, time.Time, time.Time) ([]subsvc.ExpiringSubscription, error) {
	return f.expiring, f.err("ExpiringLive")
}

func (f *fakePorts) SalesBreakdown(context.Context, time.Time, time.Time) (ordersvc.SalesBreakdown, error) {
	return f.sales, f.err("SalesBreakdown")
}

func (f *fakePorts) LegacyLastPaidByUser(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	f.legacyIDs = append(f.legacyIDs, ids)
	out := map[uuid.UUID]decimal.Decimal{}
	for _, id := range ids {
		if v, ok := f.legacyPaid[id]; ok {
			out[id] = v
		}
	}
	return out, f.err("LegacyLastPaidByUser")
}

func (f *fakePorts) LastPaidAmounts(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error) {
	f.paidBatches = append(f.paidBatches, len(ids))
	out := map[uuid.UUID]decimal.Decimal{}
	for _, id := range ids {
		if v, ok := f.lastPaid[id]; ok {
			out[id] = v
		}
	}
	return out, f.err("LastPaidAmounts")
}

func (f *fakePorts) ReportNodeCounts(context.Context, time.Time) (nodesvc.ReportNodeCounts, error) {
	return f.nodeCounts, f.err("ReportNodeCounts")
}

func (f *fakePorts) OfflineNodes(context.Context, time.Time, int) (nodesvc.OfflineNodes, error) {
	return f.offline, f.err("OfflineNodes")
}

func (f *fakePorts) CertAttentionNodes(context.Context, time.Time, int) (nodesvc.CertAttention, error) {
	return f.certs, f.err("CertAttentionNodes")
}

func (f *fakePorts) ConfigLaggingCount(context.Context) (int64, error) {
	return f.configLagging, f.err("ConfigLaggingCount")
}

func (f *fakePorts) NodeLabels(context.Context, []uuid.UUID) (map[uuid.UUID]nodesvc.NodeLabel, error) {
	return f.nodeLabels, f.err("NodeLabels")
}

func (f *fakePorts) Enabled(context.Context) (bool, error) { return f.sitesOn, f.err("Enabled") }

func (f *fakePorts) OldestSiteDay(context.Context) (string, error) {
	return f.siteSince, f.err("OldestSiteDay")
}

func (f *fakePorts) TopSites(_ context.Context, from, to string, _ int) (accesssvc.SiteVisits, error) {
	f.siteRange = [2]string{from, to}
	return f.sites, f.err("TopSites")
}

func (f *fakePorts) NodeTrafficBuckets(_ context.Context, from, to time.Time, unit, _ string, nodeID *uuid.UUID) ([]usagesvc.NodeTrafficBucket, error) {
	f.trafficCalls = append(f.trafficCalls, [2]time.Time{from, to})
	f.trafficUnit, f.trafficNode = unit, nodeID
	return f.nodeTraffic, f.err("NodeTrafficBuckets")
}

func (f *fakePorts) OldestNodeTraffic(context.Context, *uuid.UUID) (time.Time, bool, error) {
	return f.nodeSince, !f.nodeSince.IsZero(), f.err("OldestNodeTraffic")
}

func (f *fakePorts) OldestUserTraffic(context.Context) (time.Time, bool, error) {
	return f.userSince, !f.userSince.IsZero(), f.err("OldestUserTraffic")
}

func (f *fakePorts) TrafficBySubscription(_ context.Context, from, to time.Time) ([]usagesvc.SubscriptionTraffic, error) {
	f.trafficCalls = append(f.trafficCalls, [2]time.Time{from, to})
	return f.subTraffic, f.err("TrafficBySubscription")
}

func (f *fakePorts) RevenueByDay(_ context.Context, from, to time.Time) ([]ledgersvc.RevenueDay, error) {
	f.revenueCalls = append(f.revenueCalls, [2]time.Time{from, to})
	return f.revenueDays, f.err("RevenueByDay")
}

func (f *fakePorts) RevenueTotals(context.Context) (ledgersvc.RevenueTotal, error) {
	return f.revenueTotal, f.err("RevenueTotals")
}

func (f *fakePorts) CheckDrift(context.Context) (integrity.Result, error) {
	if r, ok := f.checks["CheckDrift"]; ok {
		return r, f.err("CheckDrift")
	}
	return integrity.Result{Count: f.drift, Sample: []string{}}, f.err("CheckDrift")
}

func (f *fakePorts) ReportOrderCounts(context.Context, time.Time, time.Time) (ordersvc.ReportOrderCounts, error) {
	return f.orderCounts, f.err("ReportOrderCounts")
}

func (f *fakePorts) PendingStaleCount(context.Context, time.Time) (int64, error) {
	if f.pendingStale != 0 {
		return f.pendingStale, f.err("PendingStaleCount")
	}
	return f.orderCounts.PendingStale, f.err("PendingStaleCount")
}

func (f *fakePorts) StuckCallbackCount(context.Context, time.Time) (int64, error) {
	return f.stuck, f.err("StuckCallbackCount")
}

func (f *fakePorts) PendingApplicationCount(context.Context) (int64, error) {
	return f.resellerApps, f.err("PendingApplicationCount")
}

func (f *fakePorts) PendingWithdrawalSums(context.Context) (commissionsvc.PendingWithdrawalSum, error) {
	return f.withdrawals, f.err("PendingWithdrawalSums")
}

func (f *fakePorts) OpenTicketStats(context.Context, time.Time) (supportsvc.OpenTicketStats, error) {
	return f.tickets, f.err("OpenTicketStats")
}

func (f *fakePorts) DeliveryBacklog(context.Context, time.Time) (notifysvc.DeliveryBacklog, error) {
	return f.backlog, f.err("DeliveryBacklog")
}

func (f *fakePorts) DeliveryCountsByChannel(context.Context, time.Time) (map[string]notifysvc.ChannelDeliveryCounts, error) {
	return f.channels, f.err("DeliveryCountsByChannel")
}

func (f *fakePorts) ActivityByDay(_ context.Context, from, to time.Time, a auditsvc.ActivityActions) ([]auditsvc.ActivityDay, error) {
	f.activityCalls = append(f.activityCalls, [2]time.Time{from, to})
	f.actions = append(f.actions, a)
	return f.activityDays, f.err("ActivityByDay")
}

// fakeRedis 是 Redis 端口。
type fakeRedis struct{ err error }

func (f fakeRedis) Ping(context.Context) error { return f.err }

// testEnv 是一套装好假实现的 service。
type testEnv struct {
	svc   *Service
	store *fakeStore
	ports *fakePorts
	audit *fakeAudit
	tx    *fakeTx
	redis *fakeRedis
}

// newTestEnv 构造 service；时钟钉在 testNow，备份目录默认空（用例自己用 t.TempDir() 改 svc.opt.BackupDir）。
func newTestEnv() *testEnv {
	st := newFakeStore()
	p := newFakePorts()
	au := &fakeAudit{}
	tx := &fakeTx{}
	rd := &fakeRedis{}
	deps := Deps{
		Settings: p, Users: p, Subscriptions: p, Nodes: p, Usage: p, Sites: p, Ledger: p, Orders: p, Payments: p, Plans: p,
		Commissions: p, Resellers: p, Giftcards: p, Tickets: p, Notices: p, Activity: p, Redis: rd,
	}
	svc := newService(st, tx, au, deps, Options{})
	svc.now = func() time.Time { return testNow }
	return &testEnv{svc: svc, store: st, ports: p, audit: au, tx: tx, redis: rd}
}

// dec 把字符串解析成 decimal，测试里写金额用。
func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// 每日日报用到的端口（daily_test.go）
func (f *fakePorts) TopupTotals(context.Context, time.Time, time.Time) (ordersvc.KindSales, error) {
	return f.topup, f.err("TopupTotals")
}

func (f *fakePorts) TicketsCreated(context.Context, time.Time, time.Time) (int64, error) {
	return f.ticketsNew, f.err("TicketsCreated")
}

func (f *fakePorts) AdminDailyReportEnabled(context.Context) (bool, error) {
	return f.dailyOn, f.err("AdminDailyReportEnabled")
}

func (f *fakePorts) NotifyAdminsDaily(_ context.Context, r notifysvc.DailyReport) (bool, error) {
	f.daily = append(f.daily, r)
	return true, f.err("NotifyAdminsDaily")
}

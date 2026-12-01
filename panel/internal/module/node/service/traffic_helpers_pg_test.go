package service

// 流量、在线、指标入账 PG 测试的环境与夹具。留档、小时汇总、在线来源用真的 usage service；扣量用假实现
//（扣量本身在 subscription 模块另有 PG 测试）；订阅、服务器、节点用最小 SQL 行。

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	usagerepo "github.com/aegispanel/aegis/internal/module/usage/repo"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// memberKey 是名单里的一项：节点上的一个用户。
type memberKey struct {
	NodeID uuid.UUID
	UID    int64
}

// fakeMembers 是 map 实现的名单成员判定。
type fakeMembers map[memberKey]bool

func (f fakeMembers) Has(nodeID uuid.UUID, uid int64) bool {
	return f[memberKey{NodeID: nodeID, UID: uid}]
}

// fakeCharger 是内存里的 usage 扣量端口（usagesvc.TrafficCharger）：按 subs 回 uid → 订阅，记下每次扣量的入参。
type fakeCharger struct {
	mu    sync.Mutex
	subs  map[int64]uuid.UUID
	calls [][]subsvc.TrafficCharge
}

func (f *fakeCharger) lookup(uids []int64) map[int64]uuid.UUID {
	out := map[int64]uuid.UUID{}
	for _, uid := range uids {
		if id, ok := f.subs[uid]; ok {
			out[uid] = id
		}
	}
	return out
}

func (f *fakeCharger) ChargeTraffic(_ context.Context, charges []subsvc.TrafficCharge) (map[int64]uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]subsvc.TrafficCharge(nil), charges...))
	uids := make([]int64, 0, len(charges))
	for _, c := range charges {
		uids = append(uids, c.UID)
	}
	return f.lookup(uids), nil
}

func (f *fakeCharger) SubscriptionIDsByNodeUIDs(_ context.Context, uids []int64) (map[int64]uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookup(uids), nil
}

func (f *fakeCharger) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// withUsage 给不测入账的环境装上真的 usage service：节点列表在线与流量、设备计数、看板、保留都经它读写，扣量用假实现。
func withUsage(svc *Service, r *usagerepo.Repo) {
	svc.UseUsage(usagesvc.New(r, &fakeCharger{subs: map[int64]uuid.UUID{}}, testDeviceKeys{}))
}

// trafficEnv 是入账测试的环境，缺省跑在回滚事务里（提交后钩子不执行），newTrafficCommitEnv 的真提交。服务的时钟钉在当前整点后 30 分钟，hour 是那个整点，
// 免得测试跨整点时小时汇总落到两行。
type trafficEnv struct {
	svc     *Service
	usage   *usagesvc.Service
	charger *fakeCharger
	// defense 是假的节点防御端口（security 的真实现在 security 模块测）
	defense *fakeDefense
	hour    time.Time
	exec    func(ctx context.Context, q string, args ...any) error
	row     func(ctx context.Context, q string, args ...any) *sql.Row
}

// newTrafficEnv 的用例整例回滚（testkit.TxCtx）。
func newTrafficEnv(t *testing.T) (*trafficEnv, context.Context) {
	t.Helper()
	return setupTrafficEnv(t, false)
}

// newTrafficCommitEnv 的用例真提交（查事务边界：冲突回滚后什么都没留下）。数据留在本进程的测试库里，按自己建的 id 查。
func newTrafficCommitEnv(t *testing.T) (*trafficEnv, context.Context) {
	t.Helper()
	return setupTrafficEnv(t, true)
}

func setupTrafficEnv(t *testing.T, commit bool) (*trafficEnv, context.Context) {
	t.Helper()
	d := testkit.DB(t)
	svc := New(repo.New(d), tx.NewManager(d), nil, nil)
	ch := &fakeCharger{subs: map[int64]uuid.UUID{}}
	u := usagesvc.New(usagerepo.New(d), ch, testDeviceKeys{})
	svc.UseUsage(u)
	svc.UseSiteSettings(fakeSite{tz: "UTC"})
	def := &fakeDefense{}
	svc.UseDefense(def)
	fixed := time.Now().UTC().Truncate(time.Hour).Add(30 * time.Minute)
	svc.now = func() time.Time { return fixed }
	e := &trafficEnv{
		svc: svc, usage: u, charger: ch, defense: def, hour: fixed.Truncate(time.Hour),
		exec: func(ctx context.Context, q string, args ...any) error { return d.Conn(ctx).Exec(q, args...).Error },
		row:  func(ctx context.Context, q string, args ...any) *sql.Row { return d.Conn(ctx).Raw(q, args...).Row() },
	}
	ctx := context.Background()
	if !commit {
		ctx = testkit.TxCtx(t, d)
	}
	return e, reqid.With(ctx, reqid.New())
}

func (e *trafficEnv) mustExec(t *testing.T, ctx context.Context, q string, args ...any) {
	t.Helper()
	if err := e.exec(ctx, q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

func (e *trafficEnv) count(t *testing.T, ctx context.Context, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := e.row(ctx, q, args...).Scan(&n); err != nil {
		t.Fatalf("%q: %v", q, err)
	}
	return n
}

// seedTrafficServer 插一台服务器。
func seedTrafficServer(t *testing.T, ctx context.Context, e *trafficEnv) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name) VALUES (?) RETURNING id`, poolRandName(t, "tsrv")).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// seedTrafficNode 在服务器上插一个草稿节点（serverID 为 nil 时不挂服务器），倍率如 "1.50"。
func seedTrafficNode(t *testing.T, ctx context.Context, e *trafficEnv, serverID *uuid.UUID, rate string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.row(ctx, `INSERT INTO nodes (name, server_id, traffic_rate) VALUES (?, ?, ?::numeric) RETURNING id`,
		poolRandName(t, "tnode"), serverID, rate).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// seedTrafficSub 插最小的一份订阅，并登记进假扣量的 uid → 订阅。
func seedTrafficSub(t *testing.T, ctx context.Context, e *trafficEnv) (uuid.UUID, int64) {
	t.Helper()
	var userID, planID, versionID, subID uuid.UUID
	var uid int64
	if err := e.row(ctx, `INSERT INTO users (email) VALUES (?) RETURNING id`, poolRandName(t, "tu")+"@example.test").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO plans (code, name, kind) VALUES (?, ?, 'subscription') RETURNING id`, poolRandName(t, "tp"), "流量测试套餐").Scan(&planID); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO plan_versions (plan_id, version, max_devices) VALUES (?, 1, 3) RETURNING id`, planID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO subscriptions (user_id, plan_id, plan_version_id, current_period_start, current_period_end,
		snapshot_amount, snapshot_interval, snapshot_interval_count)
		VALUES (?, ?, ?, now(), now() + interval '30 days', 10, 'month', 1) RETURNING id, node_uid`,
		userID, planID, versionID).Scan(&subID, &uid); err != nil {
		t.Fatal(err)
	}
	e.charger.subs[uid] = subID
	return subID, uid
}

// testDeviceKeys 是测试用的设备键 HMAC（固定密钥）。
type testDeviceKeys struct{}

func (testDeviceKeys) HMAC(info string, data []byte) []byte {
	m := hmac.New(sha256.New, []byte("test-"+info))
	m.Write(data)
	return m.Sum(nil)
}

// fakeDefense 是 node 测试用的节点防御端口：记下在线入账交来的认证来源与委托的保留期清理，其余空实现。
type fakeDefense struct {
	mu     sync.Mutex
	auth   [][]netip.Addr
	purged []string
}

func (f *fakeDefense) IngestDefense(context.Context, uuid.UUID, securitysvc.DefenseReport) error {
	return nil
}

func (f *fakeDefense) DefenseSettings(context.Context) (securitysvc.DefenseSettings, error) {
	return securitysvc.DefenseSettings{}, nil
}

func (f *fakeDefense) DefenseSettingsFor(context.Context, uuid.UUID) (securitysvc.DefenseSettings, error) {
	return securitysvc.DefenseSettings{}, nil
}

func (f *fakeDefense) CurrentDefenseBundle(context.Context) (securitysvc.DefenseBundleInfo, bool, error) {
	return securitysvc.DefenseBundleInfo{}, false, nil
}

func (f *fakeDefense) RecordAuthSources(_ context.Context, ips []netip.Addr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, append([]netip.Addr(nil), ips...))
}

func (f *fakeDefense) PurgeDefenseRetention(_ context.Context, table string, _ time.Time, _ int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purged = append(f.purged, table)
	return 7, nil
}

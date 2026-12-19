package service

// 节点防御 PG 测试的环境与夹具（2026-11-12 批 4.5b 从 node 迁入）。security 的 *Service 装真的审计与事务。
// 节点侧端口用 testNodes：服务器 / 节点 / 权限组事实与自家服务器地址走 node repo 的真 SQL；ASN 表与灰名单名单由测试直接放进来；
// 配置纪元只数提交后的推进次数。（node 的 service 引用了本包，这里的内部测试不能再引用它，否则成环。）
// node 一侧的端口实现（DDNS 解析、名单拉取与缩水守卫、在线入账交给本模块的地址）在 node 的 defense_port_pg_test.go。
// 没有 PANDORA_TEST_DATABASE_URL 时 testkit.DB 自动跳过。

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	auditrepo "github.com/aegispanel/aegis/internal/module/audit/repo"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	noderepo "github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// testNodes 是测试用的节点侧端口（也当来源分类用）。
type testNodes struct {
	r *noderepo.Repo

	mu       sync.Mutex
	table    *ipintel.Table
	tableSHA string
	// greys 是灰名单名单配置；greySets 是各名单当前的数据（没有的视为还没拉到）
	greys    []GreyList
	greySets map[string]*ipintel.PrefixSet

	// configBumps 是提交后推进配置纪元的次数（node 的 MarkConfigChanged 同样登记在提交后，同一事务只算一次）
	configBumps atomic.Int64
}

var _ DefenseNodes = (*testNodes)(nil)

// setIntel 放进一份 ASN 表与它的摘要（规则包内容哈希用）。
func (n *testNodes) setIntel(tb *ipintel.Table, sha string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.table, n.tableSHA = tb, sha
}

func (n *testNodes) DefenseIntelTable(context.Context) (*ipintel.Table, string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.table, n.tableSHA
}

func (n *testNodes) DefenseIntelStatus(context.Context) (IPIntelStatusView, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return IPIntelStatusView{Source: "iptoasn", Loaded: n.table != nil}, nil
}

// ClassifySource 按放进来的 ASN 表归类（与 node 的写法一致；测试里没有 ip2region 与 Tor / 云名单），没有表就是 unknown。
func (n *testNodes) ClassifySource(_ context.Context, addr netip.Addr) ipintel.Class {
	n.mu.Lock()
	tb := n.table
	n.mu.Unlock()
	in := ipintel.Input{}
	if info, ok := tb.Lookup(addr); ok {
		in.Found, in.ASN, in.ASName, in.Country = true, info.ASN, info.Name, info.Country
	}
	return ipintel.Classify(in)
}

// setGreyLists 换灰名单名单配置（级别为 0 的不算灰名单，与 node 一样跳过）；已放进的数据按名字保留。
func (n *testNodes) setGreyLists(lists ...GreyList) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.greys = nil
	for _, l := range lists {
		if l.Grey != 0 {
			n.greys = append(n.greys, l)
		}
	}
}

// setGreySet 放进一个灰名单名单的数据（name 是带 grey_ 前缀的全名）。
func (n *testNodes) setGreySet(name string, set *ipintel.PrefixSet) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.greySets == nil {
		n.greySets = map[string]*ipintel.PrefixSet{}
	}
	n.greySets[name] = set
}

func (n *testNodes) DefenseGreyLists(context.Context) []GreyList {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]GreyList(nil), n.greys...)
}

func (n *testNodes) DefenseGreyListSet(_ context.Context, name string) *ipintel.PrefixSet {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.greySets[name]
}

// DefenseListStatus 是 node 缺省的三个名单（没拉到）加上灰名单名单（有数据的算已加载）。
func (n *testNodes) DefenseListStatus(context.Context) ([]IPListStatusView, error) {
	out := []IPListStatusView{{Name: "list_tor_exit"}, {Name: "list_aws"}, {Name: "list_gcp"}}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, g := range n.greys {
		out = append(out, IPListStatusView{Name: g.Name, Loaded: n.greySets[g.Name] != nil})
	}
	return out, nil
}

// DefenseInfraAddrs 是库里记的自家服务器地址（DDNS 域名的解析在 node 测）。
func (n *testNodes) DefenseInfraAddrs(ctx context.Context) ([]string, error) {
	rows, err := n.r.ServerPublicAddrs(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if r.IPv4 != "" {
			out = append(out, r.IPv4)
		}
		if r.IPv6 != "" {
			out = append(out, r.IPv6)
		}
	}
	return out, nil
}

// DefenseInfraExactAddrs 同上，但填了 DDNS 域名的服务器不列（测试不解析域名，等于解析失败）。
func (n *testNodes) DefenseInfraExactAddrs(ctx context.Context) ([]string, error) {
	rows, err := n.r.ServerPublicAddrs(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if r.DDNSHost != "" {
			continue
		}
		if r.IPv4 != "" {
			out = append(out, r.IPv4)
		}
		if r.IPv6 != "" {
			out = append(out, r.IPv6)
		}
	}
	return out, nil
}

func (n *testNodes) MarkConfigChanged(ctx context.Context) {
	tx.AfterCommit(ctx, "node:config_changed", func(context.Context) { n.configBumps.Add(1) })
}

func (n *testNodes) DefenseServerNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return n.r.DefenseServerNames(ctx, ids)
}

func (n *testNodes) DefenseNodeNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return n.r.DefenseNodeNames(ctx, ids)
}

func (n *testNodes) DefensePools(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]DefensePool, error) {
	rows, err := n.r.PoolFacts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]DefensePool, len(rows))
	for _, r := range rows {
		out[r.ID] = DefensePool{Name: r.Name, Disabled: r.Status == "disabled"}
	}
	return out, nil
}

func (n *testNodes) DefenseServerPools(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, []ServerPool, error) {
	rows, err := n.r.ServerPools(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	var servers []uuid.UUID
	var pairs []ServerPool
	seen := map[uuid.UUID]bool{}
	for _, r := range rows {
		if !seen[r.ServerID] {
			seen[r.ServerID] = true
			servers = append(servers, r.ServerID)
		}
		if r.PoolID != nil {
			pairs = append(pairs, ServerPool{ServerID: r.ServerID, PoolID: *r.PoolID})
		}
	}
	return servers, pairs, nil
}

// trafficEnv 是防御测试的环境：svc 是被测的 security service，nodes 是节点侧端口。
// 回滚环境（newTrafficEnv）里提交后钩子不执行；要核对配置纪元用真提交环境（newDefenseEnvCommitted，用例自己清理改过的行）。
// svc 的时钟钉在当前整点后 30 分钟，hour 是那个整点，免得测试跨整点时小时汇总落到两行。
type trafficEnv struct {
	svc   *Service
	nodes *testNodes
	hour  time.Time
	exec  func(ctx context.Context, q string, args ...any) error
	row   func(ctx context.Context, q string, args ...any) *sql.Row
}

func newTrafficEnv(t *testing.T) (*trafficEnv, context.Context) { return newDefenseEnv(t, false) }

func newDefenseEnvCommitted(t *testing.T) (*trafficEnv, context.Context) {
	return newDefenseEnv(t, true)
}

func newDefenseEnv(t *testing.T, committed bool) (*trafficEnv, context.Context) {
	t.Helper()
	d := testkit.DB(t)
	auditSvc, err := auditsvc.New(auditrepo.New(d), identMasterKeys(t, 0x01))
	if err != nil {
		t.Fatal(err)
	}
	e := &trafficEnv{
		nodes: &testNodes{r: noderepo.New(d)},
		exec:  func(ctx context.Context, q string, args ...any) error { return d.Conn(ctx).Exec(q, args...).Error },
		row:   func(ctx context.Context, q string, args ...any) *sql.Row { return d.Conn(ctx).Raw(q, args...).Row() },
	}
	ctx := context.Background()
	if !committed {
		ctx = testkit.TxCtx(t, d)
	}
	svc := New(repo.New(d), auditSvc, nil)
	svc.UseTx(tx.NewManager(d))
	if committed { // 与迁入前的真提交环境一样带封存器（要签发规则包）
		sealer, err := crypto.NewSealer(bytes.Repeat([]byte{0x42}, 32), 1)
		if err != nil {
			t.Fatal(err)
		}
		svc.UseDefenseSealer(sealer)
	}
	svc.UseIPClass(e.nodes)
	svc.UseDefenseNodes(e.nodes)
	fixed := time.Now().UTC().Truncate(time.Hour).Add(30 * time.Minute)
	svc.now = func() time.Time { return fixed }
	e.svc, e.hour = svc, fixed.Truncate(time.Hour)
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

// loadIntel 放进一份按 iptoasn 格式写的 ASN 数据（摘要取原文的 sha256，与 node 存的口径一样）。
func (e *trafficEnv) loadIntel(t *testing.T, tsv string) {
	t.Helper()
	tb, err := ipintel.ParseIP2ASN(strings.NewReader(tsv), ipintel.DefaultParseLimits)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(tsv))
	e.nodes.setIntel(tb, hex.EncodeToString(sum[:]))
}

// intelTable 是节点侧端口当前给的 ASN 表（没有时为 nil）。
func intelTable(ctx context.Context, svc *Service) *ipintel.Table {
	tb, _ := svc.nodes.DefenseIntelTable(ctx)
	return tb
}

// seedTrafficServer 插一台在役（ready）服务器：防御的服务器列表只认在役的。
func seedTrafficServer(t *testing.T, ctx context.Context, e *trafficEnv) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name, status) VALUES (?, 'ready') RETURNING id`, poolRandName(t, "tsrv")).Scan(&id); err != nil {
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

func poolRandName(t *testing.T, prefix string) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s%s", prefix, hex.EncodeToString(b))
}

func identMasterKeys(t *testing.T, b byte) *crypto.Keys {
	t.Helper()
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

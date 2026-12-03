package service

// 分流规则集（rule_sets.go、geosite.go）的 PostgreSQL 集成测试：配置组装里的改写、能力门、暂缓，与 geosite 域名表的下载。
// 数据源是本地 httptest（TLS）服务与 protowire 现造的小 dlc.dat，不碰外网；分类名与域名都是虚构的。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// 用了「国家/地区」条件的节点：服务器全部在线机器都报 rule_sets_v1 才下发，否则跳过并写原因；下发的文档带 rule_set 与
// rule_sets、规则集内容挂在文档上；网段还在算时暂缓（下发路径给 Hold 文档，只读路径当跳过显示「暂缓」）。
func TestRuleSetsConfigGatePG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	sid := rtServer(t, ctx, e, "ready")
	nid := rtNode(t, ctx, e, sid, "active", 30444)
	plain := rtNode(t, ctx, e, sid, "active", 30445)
	if err := e.exec(ctx, `INSERT INTO node_routes (node_id, priority, sort_order, matcher, outbound_tag) VALUES (?, 10, 0, '{"geoip":["CN"]}', 'block')`, nid); err != nil {
		t.Fatal(err)
	}
	g := &fakeGeoSets{ready: true, version: 1, sets: map[string][]netip.Prefix{"cn": {netip.MustParsePrefix("198.51.100.0/24")}}}
	e.svc.UseGeoIPSets(g)
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	e.svc.UseSessions(m)
	if err := e.svc.repo.EnsureMainInstance(ctx, sid, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	open := func(features ...string) *Session {
		t.Helper()
		s, err := m.OpenInstanceVerified(ctx, sid, sid, Hello{Features: features}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close(ErrSessionPeerGone) })
		return s
	}

	old := open()
	// 能力门在取数据之前：数据还没备好时，不支持规则集的服务器照样按能力跳过、写能力原因，不记成暂缓
	// （只有旧实例；新旧实例混跑，第二台机器报了 rule_sets_v1 也不够）。
	g.ready = false
	gatedNotHeld := func(what string) {
		t.Helper()
		docs, err := e.svc.ServerConfigs(ctx, []uuid.UUID{sid})
		if err != nil {
			t.Fatal(err)
		}
		if d := cdFindDoc(docs[sid], nid); d.NodeID != uuid.Nil {
			t.Fatalf("%s：用了规则集的节点不该下发，也不该是暂缓文档：%+v", what, d)
		}
		_, skips, err := e.svc.serverConfigsWithSkips(ctx, []uuid.UUID{sid})
		if err != nil || skips[nid].Hold || skips[nid].Reason != nodeRuleSetsUnsupportedMsg {
			t.Fatalf("%s：应按能力跳过、不记暂缓：%+v %v", what, skips[nid], err)
		}
	}
	gatedNotHeld("只有旧实例")
	other := uuid.New()
	if err := e.exec(ctx, `INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, other, sid); err != nil {
		t.Fatal(err)
	}
	mixed, err := m.OpenInstanceVerified(ctx, sid, other, Hello{Features: []string{FeatureRuleSets}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gatedNotHeld("新旧实例混跑")
	mixed.Close(ErrSessionPeerGone)
	g.ready = true

	docs, skips, err := e.svc.serverConfigsWithSkips(ctx, []uuid.UUID{sid})
	if err != nil {
		t.Fatal(err)
	}
	if cdFindDoc(docs[sid], nid).NodeID != uuid.Nil || skips[nid].Reason != nodeRuleSetsUnsupportedMsg {
		t.Fatalf("旧节点端应跳过用了规则集的节点：%+v", skips[nid])
	}
	if d := cdFindDoc(docs[sid], plain); d.NodeID != plain || strings.Contains(string(d.JSON), "rule_set") {
		t.Fatalf("没用规则集的节点照发、文档不带规则集：%s", d.JSON)
	}
	old.Close(ErrSessionPeerGone)

	open(FeatureRuleSets)
	docs, err = e.svc.ServerConfigs(ctx, []uuid.UUID{sid})
	if err != nil {
		t.Fatal(err)
	}
	d := cdFindDoc(docs[sid], nid)
	var cfg struct {
		Routes []struct {
			Matcher map[string]any `json:"matcher"`
		} `json:"routes"`
		RuleSets map[string]string `json:"rule_sets"`
	}
	if err := json.Unmarshal(d.JSON, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(d.RuleSets) != 1 || cfg.RuleSets["geoip-cn"] != d.RuleSets[0].SHA256 || string(d.RuleSets[0].Content) != `{"ip_cidr":["198.51.100.0/24"]}` {
		t.Fatalf("规则集：%s %+v", d.JSON, d.RuleSets)
	}
	if len(cfg.Routes) != 1 || fmt.Sprint(cfg.Routes[0].Matcher["rule_set"]) != "[geoip-cn]" || cfg.Routes[0].Matcher["geoip"] != nil {
		t.Fatalf("matcher 应改写成 rule_set：%v", cfg.Routes)
	}
	sum := sha256.Sum256(d.JSON)
	if d.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("摘要不是实发字节的")
	}

	g.ready = false
	docs, err = e.svc.ServerConfigs(ctx, []uuid.UUID{sid})
	if err != nil {
		t.Fatal(err)
	}
	if d := cdFindDoc(docs[sid], nid); !d.Hold {
		t.Fatalf("网段还在算应给暂缓文档：%+v", d)
	}
	if _, skips, _ = e.svc.serverConfigsWithSkips(ctx, []uuid.UUID{sid}); !skips[nid].Hold || !strings.Contains(skips[nid].Reason, "暂缓") {
		t.Fatalf("只读路径应显示暂缓：%+v", skips[nid])
	}
}

// fakeDLC 现造一份 dlc.dat：n 个分类 cat0…；google 分类含后缀、完整域名、关键字、正则（跳过）与带 @cn 属性的条目。
func fakeDLC(n int) []byte {
	domain := func(typ uint64, value string, attrs ...string) []byte {
		var b []byte
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, typ)
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, value)
		for _, a := range attrs {
			var at []byte
			at = protowire.AppendTag(at, 1, protowire.BytesType)
			at = protowire.AppendString(at, a)
			b = protowire.AppendTag(b, 3, protowire.BytesType)
			b = protowire.AppendBytes(b, at)
		}
		return b
	}
	site := func(name string, domains ...[]byte) []byte {
		var b []byte
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, name)
		for _, d := range domains {
			b = protowire.AppendTag(b, 2, protowire.BytesType)
			b = protowire.AppendBytes(b, d)
		}
		return b
	}
	var out []byte
	add := func(s []byte) {
		out = protowire.AppendTag(out, 1, protowire.BytesType)
		out = protowire.AppendBytes(out, s)
	}
	add(site("GOOGLE", domain(2, "google.example"), domain(3, "www.google.example"), domain(0, "googlekw"), domain(1, `^re\.example$`), domain(2, "google-cn.example", "cn")))
	for i := range n {
		add(site(fmt.Sprintf("cat%d", i), domain(2, fmt.Sprintf("c%d.example", i))))
	}
	return out
}

// fakeGeoSiteRelease 是假的发布处：/latest/<文件> 跳 hops 次（缺省 2 次，同 GitHub：latest → 版本 → 附件存储）到 /v/<文件>；
// plainTo 非空时最后一跳改去这个 http 地址并带一个签名查询串；badSum 为真时校验和文件给错的摘要。
type fakeGeoSiteRelease struct {
	dat     atomic.Pointer[[]byte]
	badSum  atomic.Bool
	hops    atomic.Int32
	plainTo atomic.Pointer[string]
	datHits atomic.Int32
	sumHits atomic.Int32
	srv     *httptest.Server
}

func newGeoSiteSource(t *testing.T, dat []byte) *fakeGeoSiteRelease {
	t.Helper()
	g := &fakeGeoSiteRelease{}
	g.dat.Store(&dat)
	g.hops.Store(2)
	hop := func(w http.ResponseWriter, r *http.Request, left int, file string) {
		switch {
		case left > 1:
			http.Redirect(w, r, fmt.Sprintf("/hop/%d/%s", left-1, file), http.StatusFound)
		case g.plainTo.Load() != nil:
			http.Redirect(w, r, *g.plainTo.Load()+"/v/"+file+"?sig=fake-signature-0001", http.StatusFound)
		default:
			http.Redirect(w, r, "/v/"+file, http.StatusFound)
		}
	}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if file, ok := strings.CutPrefix(r.URL.Path, "/latest/"); ok {
			hop(w, r, int(g.hops.Load()), file)
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/hop/"); ok {
			k, file, _ := strings.Cut(rest, "/")
			left, _ := strconv.Atoi(k)
			hop(w, r, left, file)
			return
		}
		switch r.URL.Path {
		case "/v/dlc.dat":
			g.datHits.Add(1)
			_, _ = w.Write(*g.dat.Load())
		case "/v/dlc.dat.sha256sum":
			g.sumHits.Add(1)
			sum := sha256.Sum256(*g.dat.Load())
			if g.badSum.Load() {
				sum[0] ^= 0xff
			}
			fmt.Fprintf(w, "%s  dlc.dat\n", hex.EncodeToString(sum[:]))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

// 域名表下载：没有启用的规则用到域名分类就不出网；用到了才下（跟 https 跳转）、存库、推进配置纪元；6 小时内不再问；
// 校验和不变只取校验和；校验和不符不替换、记失败。别的进程按库里的生效版加载、展开分类（正则跳过、@属性筛选）；
// 有数据后写路由时拼错的分类名回 422。
func TestRefreshGeoSitePG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	clk := time.Now().UTC().Truncate(time.Second)
	e.svc.now = func() time.Time { return clk }
	src := newGeoSiteSource(t, fakeDLC(geoSiteMinCategories))
	e.svc.UseGeoSiteSource(src.srv.URL+"/latest/dlc.dat", src.srv.Client().Transport)

	refresh := func() (bool, error) {
		t.Helper()
		return e.svc.RefreshGeoSite(ctx)
	}
	if changed, err := refresh(); changed || err != nil || src.sumHits.Load()+src.datHits.Load() != 0 {
		t.Fatalf("没有规则用到时不应出网：%v %v hits=%d", changed, err, src.sumHits.Load()+src.datHits.Load())
	}
	sid := rtServer(t, ctx, e, "ready")
	nid := rtNode(t, ctx, e, sid, "active", 30446)
	if err := e.exec(ctx, `INSERT INTO node_routes (node_id, priority, sort_order, matcher, outbound_tag, enabled) VALUES (?, 10, 0, '{"geosite":["google"]}', 'block', false)`, nid); err != nil {
		t.Fatal(err)
	}
	if changed, _ := refresh(); changed || src.datHits.Load() != 0 {
		t.Fatal("停用的规则不算用到")
	}
	if err := e.exec(ctx, `UPDATE node_routes SET enabled = true WHERE node_id = ?`, nid); err != nil {
		t.Fatal(err)
	}
	if changed, err := refresh(); !changed || err != nil || src.datHits.Load() != 1 {
		t.Fatalf("用到了应下载：%v %v dat=%d", changed, err, src.datHits.Load())
	}
	if changed, _ := refresh(); changed || src.sumHits.Load() != 1 {
		t.Fatalf("6 小时内不应再问：sum=%d", src.sumHits.Load())
	}
	clk = clk.Add(geoSiteRefreshEvery + time.Minute)
	if changed, err := refresh(); changed || err != nil || src.sumHits.Load() != 2 || src.datHits.Load() != 1 {
		t.Fatalf("校验和没变只取校验和：%v %v sum=%d dat=%d", changed, err, src.sumHits.Load(), src.datHits.Load())
	}
	clk = clk.Add(geoSiteRefreshEvery + time.Minute)
	next := fakeDLC(geoSiteMinCategories + 1)
	src.dat.Store(&next)
	src.badSum.Store(true)
	if changed, err := refresh(); changed || err == nil {
		t.Fatalf("校验和不符应拒：%v %v", changed, err)
	}
	if st, ok, _ := e.svc.repo.GetIPIntelStatus(ctx, geoSiteSource); !ok || st.ConsecutiveFailures != 1 || st.LastError == "" {
		t.Fatalf("失败应记状态：%+v", st)
	}
	metas, err := e.svc.repo.ListIPIntelMeta(ctx, geoSiteSource)
	if err != nil || len(metas) != 1 || metas[0].Rows4 != geoSiteMinCategories+1 {
		t.Fatalf("应只有第一份（%d 个分类）：%+v %v", geoSiteMinCategories+1, metas, err)
	}

	// 另一个进程：组装配置时从库里加载生效版，按需展开分类
	other := New(e.svc.repo, e.svc.tx.(*tx.Manager), nil, nil)
	resolve := other.ruleSetResolverFor(ctx)
	gs, err := resolve("geosite", "google")
	if err != nil || string(gs.Content) != `{"domain":["www.google.example"],"domain_suffix":["google-cn.example","google.example"],"domain_keyword":["googlekw"]}` {
		t.Fatalf("展开 google（正则跳过）：%v %s", err, gs.Content)
	}
	if gs, err = resolve("geosite", "google@cn"); err != nil || string(gs.Content) != `{"domain_suffix":["google-cn.example"]}` {
		t.Fatalf("@cn 只取带属性的：%v %s", err, gs.Content)
	}
	if _, err = resolve("geosite", "nosuch"); err == nil {
		t.Fatal("没有的分类应报错")
	}

	// 有数据后写路由：拼错的分类名回 422，存在的照存
	g, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bad := RoutingInput{Routes: []RoutingRule{{Priority: 10, Matcher: json.RawMessage(`{"geosite":["gogle"]}`), OutboundTag: "block", Enabled: true}}}
	_, err = e.svc.SetGlobalRouting(ctx, g.Revision, bad)
	if ee := invWantCode(t, err, errs.ValidationFailed); !strings.Contains(ee.Fields["routes"], "gogle") {
		t.Fatalf("拼错的分类应 422 并点名：%+v", ee.Fields)
	}
	good := RoutingInput{Routes: []RoutingRule{{Priority: 10, Matcher: json.RawMessage(`{"geosite":["cat3"]}`), OutboundTag: "block", Enabled: true}}}
	if _, err := e.svc.SetGlobalRouting(ctx, g.Revision, good); err != nil {
		t.Fatalf("存在的分类应能存：%v", err)
	}
}

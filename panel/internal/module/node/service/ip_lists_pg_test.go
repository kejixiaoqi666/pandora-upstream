package service

// 前缀名单（ip_lists.go）的拉取、守卫、回滚、加载与分类接入的 PostgreSQL 集成测试。数据源用本地 httptest 服务，不碰外网。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

type listEnv struct {
	svc      *Service
	tor, aws *intelSource
	ctx      context.Context
	clk      *time.Time
}

// torText 造 n 个 Tor 出口（198.51.100.i），awsJSON 造 n 段云地址（203.0.i.0/24）。
func torText(n int) []byte {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "198.51.100.%d\n", i*2) // 隔一个放一个，互不相邻
	}
	return []byte(b.String())
}

func awsJSON(n int) []byte { return awsJSONv(n, 1) }

// awsJSONv 造 n4 段 v4（203.0.i.0/24，隔一个放一个）加 n6 段 v6（2600:i::/32，同样不相邻）。
func awsJSONv(n4, n6 int) []byte {
	var b strings.Builder
	b.WriteString(`{"prefixes":[`)
	for i := 0; i < n4; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"ip_prefix":"203.0.%d.0/24","service":"AMAZON"}`, i*2)
	}
	b.WriteString(`],"ipv6_prefixes":[`)
	for i := 0; i < n6; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"ipv6_prefix":"2600:%x::/32"}`, 0x1f00+i*2)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func listSources(tor, aws string) []ipListSource {
	return []ipListSource{
		{Name: "list_tor_exit", Short: "tor_exit", URL: tor, Parse: ipintel.ParsePrefixList, MinRows: 3, MaxShrink: 0.5},
		{Name: "list_aws", Short: "aws", URL: aws, Parse: ipintel.ParseAWSRanges, MinRows: 3, MaxShrink: 0.3, Cloud: true},
	}
}

func newListEnv(t *testing.T) *listEnv {
	t.Helper()
	d := testkit.DB(t)
	ctx := reqid.With(testkit.TxCtx(t, d), reqid.New())
	svc := New(repo.New(d), tx.NewManager(d), nil, nil)
	clk := time.Now().UTC().Truncate(time.Second)
	svc.now = func() time.Time { return clk }
	e := &listEnv{svc: svc, tor: newIntelSource(t, torText(10)), aws: newIntelSource(t, awsJSON(10)), ctx: ctx, clk: &clk}
	svc.UseIPListSources(listSources(e.tor.srv.URL, e.aws.srv.URL), e.tor.srv.Client(), ipintel.DefaultListLimits)
	return e
}

func (e *listEnv) sibling() *Service {
	s := New(e.svc.repo, e.svc.tx.(*tx.Manager), nil, nil)
	s.now = func() time.Time { return *e.clk }
	s.UseIPListSources(listSources(e.tor.srv.URL, e.aws.srv.URL), e.tor.srv.Client(), ipintel.DefaultListLimits)
	return s
}

func (e *listEnv) versions(t *testing.T, source string) (total, active int) {
	t.Helper()
	metas, err := e.svc.repo.ListIPIntelMeta(e.ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range metas {
		if m.Active {
			active++
		}
	}
	return len(metas), active
}

func hits(t *testing.T, svc *Service, ctx context.Context, ip string) (bool, string) {
	t.Helper()
	return svc.ListHits(ctx, netip.MustParseAddr(ip))
}

func TestRefreshIPListsStoresServesAndClassifiesPG(t *testing.T) {
	e := newListEnv(t)
	if tor, cloud := hits(t, e.svc, e.ctx, "198.51.100.2"); tor || cloud != "" {
		t.Fatal("还没拉过数据时不该命中")
	}
	n, err := e.svc.RefreshIPLists(e.ctx)
	if err != nil || n != 2 {
		t.Fatalf("首次应两个名单都换了数据：%d %v", n, err)
	}
	if tor, cloud := hits(t, e.svc, e.ctx, "198.51.100.4"); !tor || cloud != "" {
		t.Fatalf("Tor 出口：%v %q", tor, cloud)
	}
	if tor, cloud := hits(t, e.svc, e.ctx, "203.0.4.77"); tor || cloud != "aws" {
		t.Fatalf("云地址：%v %q", tor, cloud)
	}
	if tor, cloud := hits(t, e.svc, e.ctx, "2600:1f00::5"); tor || cloud != "aws" {
		t.Fatalf("云 IPv6：%v %q", tor, cloud)
	}
	for _, ip := range []string{"198.51.100.3", "203.0.5.1", "8.8.8.8"} {
		if tor, cloud := hits(t, e.svc, e.ctx, ip); tor || cloud != "" {
			t.Fatalf("%s 不在任何名单里：%v %q", ip, tor, cloud)
		}
	}
	// 分类接入：Tor 出口 → tor；云地址（没有 ASN 数据、AS 名无线索）→ 中等把握的机房
	if c := e.svc.ClassifySource(e.ctx, netip.MustParseAddr("198.51.100.6")); c.Kind != ipintel.KindTor || c.Confidence != ipintel.ConfHigh {
		t.Fatalf("Tor 出口应归 tor：%+v", c)
	}
	if c := e.svc.ClassifySource(e.ctx, netip.MustParseAddr("203.0.6.9")); c.Kind != ipintel.KindDatacenter || c.Confidence != ipintel.ConfMedium || c.Evidence[0] != "list:aws" {
		t.Fatalf("云地址应归机房（中等把握）：%+v", c)
	}
	if c := e.svc.ClassifySource(e.ctx, netip.MustParseAddr("8.8.4.4")); c.Kind != ipintel.KindUnknown {
		t.Fatalf("没命中就是 unknown：%+v", c)
	}

	sts, err := e.svc.IPListStatus(e.ctx)
	if err != nil || len(sts) != 2 {
		t.Fatalf("%v %v", sts, err)
	}
	for _, st := range sts {
		if !st.Loaded || st.LastSuccessAt == nil || st.LastError != "" || st.Failures != 0 || st.Stale || st.FellBack {
			t.Fatalf("成功后的状态不对：%+v", st)
		}
	}
	if sts[0].Name != "list_tor_exit" || sts[0].Rows4 != 10 || sts[0].Rows6 != 0 || sts[1].Rows4 != 10 || sts[1].Rows6 != 1 {
		t.Fatalf("规模不对：%+v", sts)
	}
	if total, active := e.versions(t, "list_tor_exit"); total != 1 || active != 1 {
		t.Fatalf("应只有一份且生效：%d %d", total, active)
	}
	// 给 security 防御总览的名单状态（DefenseNodes 端口）与上面同一份
	ls, err := e.svc.DefenseListStatus(e.ctx)
	if err != nil || len(ls) != 2 || !ls[0].Loaded || ls[1].Name != "list_aws" || ls[1].Rows6 != 1 {
		t.Fatalf("端口给的名单状态不对：%+v %v", ls, err)
	}
}

func TestRefreshIPListsConditionalAndUnchangedPG(t *testing.T) {
	e := newListEnv(t)
	if _, err := e.svc.RefreshIPLists(e.ctx); err != nil {
		t.Fatal(err)
	}
	n, err := e.svc.RefreshIPLists(e.ctx)
	if err != nil || n != 0 {
		t.Fatalf("304 不算换了数据：%d %v", n, err)
	}
	if got := e.tor.ifNone.Load().(string); got != `"v1"` {
		t.Fatalf("应带 If-None-Match：%q", got)
	}
	// ETag 变了、集合没变（只是多了注释与顺序不同）：靠规范化后的校验和判定没变
	e.tor.set([]byte("# updated\n"+string(torText(10))+"\n"), `"v2"`)
	if n, err := e.svc.RefreshIPLists(e.ctx); err != nil || n != 0 {
		t.Fatalf("集合相同不该换：%d %v", n, err)
	}
	if total, _ := e.versions(t, "list_tor_exit"); total != 1 {
		t.Fatalf("集合相同不该新增数据集：%d", total)
	}
	// 真的变了
	e.tor.set(torText(12), `"v3"`)
	if n, err := e.svc.RefreshIPLists(e.ctx); err != nil || n != 1 {
		t.Fatalf("集合变了应换：%d %v", n, err)
	}
	if tor, _ := hits(t, e.svc, e.ctx, "198.51.100.24"); !tor {
		t.Fatal("应是新内容")
	}
	// 只留生效版与上一版
	for i := 0; i < 3; i++ {
		e.tor.set(torText(13+i), fmt.Sprintf(`"w%d"`, i))
		*e.clk = e.clk.Add(time.Minute)
		if _, err := e.svc.RefreshIPLists(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if total, active := e.versions(t, "list_tor_exit"); total != 2 || active != 1 {
		t.Fatalf("只留生效版与上一版：%d %d", total, active)
	}
}

func TestRefreshIPListsGuardsKeepOldPG(t *testing.T) {
	e := newListEnv(t)
	if _, err := e.svc.RefreshIPLists(e.ctx); err != nil {
		t.Fatal(err)
	}
	keep := func(what string) {
		t.Helper()
		if tor, _ := hits(t, e.svc, e.ctx, "198.51.100.4"); !tor {
			t.Fatalf("%s：旧数据应原样保留", what)
		}
		if _, cloud := hits(t, e.svc, e.ctx, "203.0.4.1"); cloud != "aws" {
			t.Fatalf("%s：另一个名单不受影响", what)
		}
	}
	for what, body := range map[string][]byte{
		"缩水过多（10→4，超过 50%）": torText(4),
		"低于下限":              torText(2),
		"坏行":                []byte(string(torText(10)) + "not-an-ip\n"),
		"全网投毒":              []byte(string(torText(10)) + "0.0.0.0/0\n"),
		"空":                 []byte("# empty\n"),
		"HTML 错误页":          []byte("<html>502</html>"),
	} {
		e.tor.set(body, `"bad-`+what+`"`)
		n, err := e.svc.RefreshIPLists(e.ctx)
		if err == nil || n != 0 || !strings.Contains(err.Error(), "list_tor_exit") {
			t.Fatalf("%s：应拒绝并报错：%d %v", what, n, err)
		}
		keep(what)
	}
	// 缩水恰好 50%（10→5）允许
	e.tor.set(torText(5), `"half"`)
	if n, err := e.svc.RefreshIPLists(e.ctx); err != nil || n != 1 {
		t.Fatalf("缩水恰好 50%% 应允许：%d %v", n, err)
	}
	// 云名单只允许缩水 30%
	e.aws.set(awsJSON(5), `"aws-half"`) // 11 → 6 行，缩水 45%
	if n, err := e.svc.RefreshIPLists(e.ctx); err == nil || n != 0 || !strings.Contains(err.Error(), "list_aws") {
		t.Fatalf("云名单缩水 45%% 应拒绝：%d %v", n, err)
	}
	st, err := e.svc.IPListStatus(e.ctx)
	if err != nil || st[1].Failures != 1 || st[1].LastError == "" || st[1].LastErrorAt == nil || !st[1].Loaded {
		t.Fatalf("失败要记状态且继续用旧数据：%+v %v", st, err)
	}
}

// 一个源挂了不影响别的名单；网络错误也保留旧数据。
func TestRefreshIPListsSourcesAreIndependentPG(t *testing.T) {
	e := newListEnv(t)
	if _, err := e.svc.RefreshIPLists(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.tor.status.Store(http.StatusInternalServerError)
	e.aws.set(awsJSON(12), `"aws2"`)
	n, err := e.svc.RefreshIPLists(e.ctx)
	if err == nil || n != 1 || !strings.Contains(err.Error(), "list_tor_exit") || strings.Contains(err.Error(), "list_aws") {
		t.Fatalf("Tor 挂了、AWS 照常更新：%d %v", n, err)
	}
	if _, cloud := hits(t, e.svc, e.ctx, "203.0.22.1"); cloud != "aws" {
		t.Fatal("AWS 应已更新")
	}
	if tor, _ := hits(t, e.svc, e.ctx, "198.51.100.4"); !tor {
		t.Fatal("Tor 应保留旧数据")
	}
	e.tor.srv.Close()
	if _, err := e.svc.RefreshIPLists(e.ctx); err == nil {
		t.Fatal("网络错误应返回错误")
	}
	if tor, _ := hits(t, e.svc, e.ctx, "198.51.100.4"); !tor {
		t.Fatal("网络错误也保留旧数据")
	}
	st, _ := e.svc.IPListStatus(e.ctx)
	if st[0].Failures != 2 || st[1].Failures != 0 {
		t.Fatalf("失败计数各记各的：%+v", st)
	}
}

func TestIPListsFollowOtherProcessAndFallBackPG(t *testing.T) {
	e := newListEnv(t)
	other := e.sibling()
	if _, err := e.svc.RefreshIPLists(e.ctx); err != nil {
		t.Fatal(err)
	}
	if tor, _ := hits(t, other, e.ctx, "198.51.100.4"); !tor {
		t.Fatal("另一个进程应从库里读到")
	}
	// 另一个进程换了数据：本进程过一个间隔后跟着换
	e.tor.set(torText(14), `"v9"`)
	*e.clk = e.clk.Add(time.Minute)
	if _, err := other.RefreshIPLists(e.ctx); err != nil {
		t.Fatal(err)
	}
	if tor, _ := hits(t, e.svc, e.ctx, "198.51.100.28"); tor {
		t.Fatal("没到比对间隔，本进程还在用旧的")
	}
	*e.clk = e.clk.Add(ipIntelRecheck + time.Second)
	if tor, _ := hits(t, e.svc, e.ctx, "198.51.100.28"); !tor {
		t.Fatal("到间隔后应跟上新数据")
	}
	// 生效版损坏：退回上一版，状态标 fellBack
	metas, err := e.svc.repo.ListIPIntelMeta(e.ctx, "list_tor_exit")
	if err != nil || len(metas) != 2 || !metas[0].Active {
		t.Fatalf("%v %v", metas, err)
	}
	d := testkit.DB(t)
	if err := d.Conn(e.ctx).Exec(`UPDATE ip_intel_datasets SET data = '\x00' WHERE id = ?`, metas[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	third := e.sibling()
	if tor, _ := hits(t, third, e.ctx, "198.51.100.4"); !tor {
		t.Fatal("应退回上一版")
	}
	if tor, _ := hits(t, third, e.ctx, "198.51.100.28"); tor {
		t.Fatal("上一版里没有 .28")
	}
	st, err := third.IPListStatus(e.ctx)
	if err != nil || !st[0].FellBack {
		t.Fatalf("应标 fellBack：%+v %v", st, err)
	}
}

func TestIPListsRejectChecksumMismatchAndStalePG(t *testing.T) {
	e := newListEnv(t)
	if _, err := e.svc.RefreshIPLists(e.ctx); err != nil {
		t.Fatal(err)
	}
	d := testkit.DB(t)
	if err := d.Conn(e.ctx).Exec(`UPDATE ip_intel_datasets SET sha256 = repeat('0', 64) WHERE source = 'list_tor_exit'`).Error; err != nil {
		t.Fatal(err)
	}
	fresh := e.sibling()
	if tor, _ := hits(t, fresh, e.ctx, "198.51.100.4"); tor {
		t.Fatal("校验和不符的数据不能用（也没有可退回的上一版）")
	}
	// 过期标记：超过 72 小时没成功拉取
	*e.clk = e.clk.Add(71 * time.Hour)
	st, _ := e.svc.IPListStatus(e.ctx)
	if st[1].Stale {
		t.Fatal("71 小时不算过期")
	}
	*e.clk = e.clk.Add(2 * time.Hour)
	st, _ = e.svc.IPListStatus(e.ctx)
	if !st[1].Stale {
		t.Fatal("超过 72 小时应标过期")
	}
}

// fetchConditional：请求头、304、非 200、体积上限（恰好等于上限放行，多一字节拒绝）。
func TestFetchConditionalPG(t *testing.T) {
	var gotUA, gotNone, gotEnc, gotMod string
	status := http.StatusOK
	body := strings.Repeat("x", 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotNone, gotEnc, gotMod = r.Header.Get("User-Agent"), r.Header.Get("If-None-Match"), r.Header.Get("Accept-Encoding"), r.Header.Get("If-Modified-Since")
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("ETag", `"e1"`)
		w.Header().Set("Last-Modified", "Fri, 30 Oct 2026 08:00:56 GMT")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	ctx := context.Background()
	prev := repo.IPIntelDatasetMeta{SourceETag: `"old"`, SourceModified: "Thu, 29 Oct 2026 08:00:56 GMT"}
	got, err := fetchConditional(ctx, srv.Client(), srv.URL, prev, true, 100, true, "ua/1")
	if err != nil || len(got.body) != 100 || got.etag != `"e1"` || got.modified == "" {
		t.Fatalf("恰好等于上限应放行：%v %+v", err, got)
	}
	if gotUA != "ua/1" || gotNone != `"old"` || gotEnc != "identity" || gotMod != prev.SourceModified {
		t.Fatalf("请求头不对：%q %q %q %q", gotUA, gotNone, gotEnc, gotMod)
	}
	if _, err := fetchConditional(ctx, srv.Client(), srv.URL, prev, false, 99, false, "ua/1"); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("多一字节应拒绝：%v", err)
	}
	if gotNone != "" || gotMod != "" || gotEnc == "identity" {
		t.Fatalf("没有旧版时不带条件头，也不强制 identity：%q %q", gotNone, gotEnc)
	}
	status = http.StatusNotModified
	if _, err := fetchConditional(ctx, srv.Client(), srv.URL, prev, true, 100, true, "ua/1"); err != errIPIntelNotModified {
		t.Fatalf("304：%v", err)
	}
	status = http.StatusBadGateway
	if _, err := fetchConditional(ctx, srv.Client(), srv.URL, prev, true, 100, true, "ua/1"); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("非 200：%v", err)
	}
}

// 生产用的名单配置：来源名、地址、解析器、下限与缩水比例都钉死，改了要有意识地改这里。
func TestDefaultIPListSources(t *testing.T) {
	want := []struct {
		name, short, url string
		minRows          int
		shrink           float64
		cloud            bool
	}{
		{"list_tor_exit", "tor_exit", "https://check.torproject.org/torbulkexitlist", 300, 0.6, false},
		{"list_aws", "aws", "https://ip-ranges.amazonaws.com/ip-ranges.json", 1000, 0.3, true},
		{"list_gcp", "gcp", "https://www.gstatic.com/ipranges/cloud.json", 60, 0.3, true},
	}
	if len(defaultIPLists) != len(want) {
		t.Fatalf("名单数 %d", len(defaultIPLists))
	}
	for i, w := range want {
		g := defaultIPLists[i]
		if g.Name != w.name || g.Short != w.short || g.URL != w.url || g.MinRows != w.minRows || g.MaxShrink != w.shrink || g.Cloud != w.cloud || g.Parse == nil {
			t.Errorf("第 %d 个名单配置不对：%+v", i, g)
		}
		if len(g.Name) > 32 {
			t.Errorf("%s 超过库里 source 列的 32 字符", g.Name)
		}
	}
	// 解析器要和格式对得上：Tor 是文本，AWS 与 GCP 是各自的 JSON
	if ps, err := defaultIPLists[0].Parse(strings.NewReader("203.0.113.9\n"), ipintel.DefaultListLimits); err != nil || len(ps) != 1 {
		t.Errorf("Tor 解析器：%v %v", ps, err)
	}
	if ps, err := defaultIPLists[1].Parse(strings.NewReader(`{"prefixes":[{"ip_prefix":"3.0.0.0/15"}]}`), ipintel.DefaultListLimits); err != nil || len(ps) != 1 {
		t.Errorf("AWS 解析器：%v %v", ps, err)
	}
	if ps, err := defaultIPLists[2].Parse(strings.NewReader(`{"prefixes":[{"ipv4Prefix":"34.1.208.0/20"}]}`), ipintel.DefaultListLimits); err != nil || len(ps) != 1 {
		t.Errorf("GCP 解析器：%v %v", ps, err)
	}
}

// 第一次拉到的名单就太小：没有旧版也要拒绝（只看下限）；v6 的缩水也要算进总数。
func TestRefreshIPListsFloorAndV6ShrinkPG(t *testing.T) {
	e := newListEnv(t)
	e.tor.set(torText(2), `"tiny"`)
	n, err := e.svc.RefreshIPLists(e.ctx)
	if err == nil || !strings.Contains(err.Error(), "list_tor_exit") || n != 1 {
		t.Fatalf("第一次就低于下限应拒绝（AWS 照常）：%d %v", n, err)
	}
	if tor, _ := hits(t, e.svc, e.ctx, "198.51.100.4"); tor {
		t.Fatal("被拒绝的名单不该生效")
	}
	// v4 不变、v6 从 10 段掉到 1 段：总数 20 → 11，缩水 45% 超过 30%
	e.aws.set(awsJSONv(10, 10), `"aws-big-v6"`)
	if _, err := e.svc.RefreshIPLists(e.ctx); err != nil && strings.Contains(err.Error(), "list_aws") {
		t.Fatalf("v6 变多是增长：%v", err)
	}
	e.aws.set(awsJSONv(10, 1), `"aws-small-v6"`)
	if n, err := e.svc.RefreshIPLists(e.ctx); err == nil || !strings.Contains(err.Error(), "list_aws") || n != 0 {
		t.Fatalf("v6 缩水应计入总数并拒绝：%d %v", n, err)
	}
	if _, cloud := hits(t, e.svc, e.ctx, "2600:1f04::1"); cloud != "aws" {
		t.Fatal("被拒绝后仍用 v6 较多的旧版")
	}
}

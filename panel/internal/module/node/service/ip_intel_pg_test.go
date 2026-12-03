package service

// IP 情报数据集的拉取、守卫、回滚与加载的 PostgreSQL 集成测试（ip_intel.go）。数据源用本地 httptest 服务，不碰外网。

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

var intelTestFloor = ipintel.Floor{Rows4: 4, Rows6: 1, ASNs: 3}

// intelTSV 造一份 n 个 v4 区间 + 2 个 v6 区间的数据：第 i 个区间 10.i.0.0/16，ASN 为 64000+i，名字带 tag。
func intelTSV(n int, tag string) []byte {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "10.%d.0.0\t10.%d.255.255\t%d\tUS\t%s-NET-%d\n", i, i, 64000+i, tag, i)
	}
	b.WriteString("2001:db8::\t2001:db8::ffff\t65000\tDE\tALIBABA-CN-NET v6\n")
	b.WriteString("2001:db9::\t2001:db9::ffff\t65001\tDE\tV6-TWO\n")
	return gzipTSV(b.String())
}

func gzipTSV(s string) []byte {
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	_, _ = zw.Write([]byte(s))
	_ = zw.Close()
	return z.Bytes()
}

// intelSource 是可切换内容与行为的假数据源。
type intelSource struct {
	body   atomic.Pointer[[]byte]
	etag   atomic.Value // string
	status atomic.Int32 // 非 0 时回这个状态码
	reqs   atomic.Int32
	ifNone atomic.Value // 最近一次请求带的 If-None-Match
	srv    *httptest.Server
}

func newIntelSource(t *testing.T, body []byte) *intelSource {
	t.Helper()
	s := &intelSource{}
	s.body.Store(&body)
	s.etag.Store(`"v1"`)
	s.ifNone.Store("")
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.reqs.Add(1)
		s.ifNone.Store(r.Header.Get("If-None-Match"))
		if code := int(s.status.Load()); code != 0 {
			w.WriteHeader(code)
			return
		}
		et := s.etag.Load().(string)
		if r.Header.Get("If-None-Match") == et {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", et)
		w.Header().Set("Last-Modified", "Fri, 30 Oct 2026 08:00:56 GMT")
		_, _ = w.Write(*s.body.Load())
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *intelSource) set(body []byte, etag string) {
	s.body.Store(&body)
	s.etag.Store(etag)
}

type intelEnv struct {
	svc  *Service
	src  *intelSource
	ctx  context.Context
	clk  *time.Time
	exec func(q string, args ...any) error
}

func newIntelEnv(t *testing.T, initial []byte) *intelEnv {
	t.Helper()
	d := testkit.DB(t)
	ctx := reqid.With(testkit.TxCtx(t, d), reqid.New())
	svc := New(repo.New(d), tx.NewManager(d), nil, nil)
	clk := time.Now().UTC().Truncate(time.Second)
	svc.now = func() time.Time { return clk }
	src := newIntelSource(t, initial)
	svc.UseIPIntelSource(src.srv.URL, src.srv.Client(), intelTestFloor, ipintel.DefaultParseLimits)
	return &intelEnv{svc: svc, src: src, ctx: ctx, clk: &clk,
		exec: func(q string, args ...any) error { return d.Conn(ctx).Exec(q, args...).Error }}
}

// 另起一个共用同一个库的 service（模拟另一个进程）。
func (e *intelEnv) sibling(t *testing.T) *Service {
	t.Helper()
	s := New(e.svc.repo, e.svc.tx.(*tx.Manager), nil, nil)
	s.now = func() time.Time { return *e.clk }
	s.UseIPIntelSource(e.src.srv.URL, e.src.srv.Client(), intelTestFloor, ipintel.DefaultParseLimits)
	return s
}

func (e *intelEnv) count(t *testing.T) (total, active int) {
	t.Helper()
	metas, err := e.svc.repo.ListIPIntelMeta(e.ctx, IPIntelSource)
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

func intelWantAS(t *testing.T, svc *Service, ctx context.Context, ip string, asn uint32) {
	t.Helper()
	got, ok := svc.IPIntelTable(ctx).Lookup(netip.MustParseAddr(ip))
	if !ok || got.ASN != asn {
		t.Fatalf("%s 应在 AS%d：%+v %v", ip, asn, got, ok)
	}
}

func TestRefreshIPIntelStoresAndServesPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if e.svc.IPIntelTable(e.ctx) != nil {
		t.Fatal("还没拉过数据时应没有表")
	}
	st, err := e.svc.IPIntelStatus(e.ctx)
	if err != nil || st.Loaded || st.LastSuccessAt != nil {
		t.Fatalf("初始状态不对：%+v %v", st, err)
	}

	changed, err := e.svc.RefreshIPIntel(e.ctx)
	if err != nil || !changed {
		t.Fatalf("首次拉取应成功并换数据：%v %v", changed, err)
	}
	intelWantAS(t, e.svc, e.ctx, "10.3.4.5", 64003)
	intelWantAS(t, e.svc, e.ctx, "2001:db8::1", 65000)

	st, err = e.svc.IPIntelStatus(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Loaded || st.Rows4 != 10 || st.Rows6 != 2 || st.ASNs != 12 || st.LastSuccessAt == nil || st.LastError != "" || st.Failures != 0 || st.Stale || st.FellBack {
		t.Fatalf("成功后的状态不对：%+v", st)
	}
	if total, active := e.count(t); total != 1 || active != 1 {
		t.Fatalf("应只有一份且生效：total=%d active=%d", total, active)
	}
}

func TestRefreshIPIntelConditionalAndUnchangedPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	// 源没变：带上 ETag，回 304，不换数据、不新增数据集
	changed, err := e.svc.RefreshIPIntel(e.ctx)
	if err != nil || changed {
		t.Fatalf("304 不该算换了数据：%v %v", changed, err)
	}
	if got := e.src.ifNone.Load().(string); got != `"v1"` {
		t.Fatalf("应带 If-None-Match：%q", got)
	}
	// ETag 变了、内容一字没变：靠 sha256 判定没变
	e.src.set(intelTSV(10, "A"), `"v2"`)
	changed, err = e.svc.RefreshIPIntel(e.ctx)
	if err != nil || changed {
		t.Fatalf("内容相同不该换：%v %v", changed, err)
	}
	if total, _ := e.count(t); total != 1 {
		t.Fatalf("内容相同不该新增数据集：%d", total)
	}
	// 真的变了
	e.src.set(intelTSV(12, "B"), `"v3"`)
	changed, err = e.svc.RefreshIPIntel(e.ctx)
	if err != nil || !changed {
		t.Fatalf("内容变了应换：%v %v", changed, err)
	}
	intelWantAS(t, e.svc, e.ctx, "10.11.0.1", 64011)
	if got, _ := e.svc.IPIntelTable(e.ctx).Lookup(netip.MustParseAddr("10.3.0.1")); got.Name != "B-NET-3" {
		t.Fatalf("应是新内容：%+v", got)
	}
}

// 只保留生效版和上一版；每次只有一份生效。
func TestRefreshIPIntelKeepsTwoVersionsPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	for i, tag := range []string{"A", "B", "C", "D"} {
		e.src.set(intelTSV(10+i, tag), fmt.Sprintf(`"e%d"`, i))
		*e.clk = e.clk.Add(time.Minute)
		if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	total, active := e.count(t)
	if total != 2 || active != 1 {
		t.Fatalf("应留两份（生效 + 上一版）：total=%d active=%d", total, active)
	}
}

// 骤降守卫：新数据比旧数据缩水超过 30% 时整份拒绝，旧数据继续用，失败记下来；之后恢复正常再成功。
func TestRefreshIPIntelShrinkGuardKeepsOldPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(20, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.src.set(intelTSV(10, "B"), `"small"`) // 20 → 10 行
	*e.clk = e.clk.Add(time.Hour)
	changed, err := e.svc.RefreshIPIntel(e.ctx)
	if changed || !errors.Is(err, ipintel.ErrBadData) {
		t.Fatalf("缩水应被守卫拒绝：%v %v", changed, err)
	}
	intelWantAS(t, e.svc, e.ctx, "10.15.0.1", 64015) // 旧表还在服务
	if _, ok := e.svc.IPIntelTable(e.ctx).Lookup(netip.MustParseAddr("10.3.0.1")); !ok {
		t.Fatal("旧表应原样保留")
	}
	st, err := e.svc.IPIntelStatus(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Failures != 1 || st.LastError == "" || st.LastErrorAt == nil || st.LastSuccessAt == nil || !st.Loaded {
		t.Fatalf("应记下失败并保留上次成功时间：%+v", st)
	}
	if total, _ := e.count(t); total != 1 {
		t.Fatalf("被拒绝的数据不该落库：%d", total)
	}

	// 再失败一次：计数累加
	if _, err := e.svc.RefreshIPIntel(e.ctx); err == nil {
		t.Fatal("同样的缩水数据应再次被拒绝")
	}
	if st, _ := e.svc.IPIntelStatus(e.ctx); st.Failures != 2 {
		t.Fatalf("连续失败应累加：%+v", st)
	}

	// 源恢复：成功后失败计数清零
	e.src.set(intelTSV(21, "C"), `"ok"`)
	if changed, err := e.svc.RefreshIPIntel(e.ctx); err != nil || !changed {
		t.Fatalf("恢复后应成功：%v %v", changed, err)
	}
	if st, _ := e.svc.IPIntelStatus(e.ctx); st.Failures != 0 || st.LastError != "" {
		t.Fatalf("成功应清掉失败状态：%+v", st)
	}
}

func TestRefreshIPIntelRejectsBadSourcesPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(){
		"HTTP 500": func() { e.src.status.Store(500) },
		"HTTP 404": func() { e.src.status.Store(404) },
		"不是 gzip":  func() { e.src.status.Store(0); e.src.set([]byte("<html>not gzip</html>"), `"x1"`) },
		"低于下限":     func() { e.src.set(intelTSV(3, "T"), `"x2"`) }, // 3 个 v4 < 下限 4
		"空 gzip": func() {
			var z bytes.Buffer
			zw := gzip.NewWriter(&z)
			_ = zw.Close()
			e.src.set(z.Bytes(), `"x3"`)
		},
	}
	for name, setup := range cases {
		e.src.status.Store(0)
		setup()
		changed, err := e.svc.RefreshIPIntel(e.ctx)
		if changed || err == nil {
			t.Errorf("%s: 应失败：%v %v", name, changed, err)
		}
		intelWantAS(t, e.svc, e.ctx, "10.5.0.1", 64005)
	}
	if total, _ := e.count(t); total != 1 {
		t.Fatalf("坏数据一份都不该落库：%d", total)
	}
}

func TestRefreshIPIntelNetworkErrorKeepsOldPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.src.srv.Close() // 源不可达
	if changed, err := e.svc.RefreshIPIntel(e.ctx); changed || err == nil {
		t.Fatalf("源不可达应失败：%v %v", changed, err)
	}
	intelWantAS(t, e.svc, e.ctx, "10.5.0.1", 64005)
}

// 另一个进程换了数据后，本进程在复核间隔之后跟上；间隔内不读库。
func TestIPIntelTableFollowsOtherProcessPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	web := e.sibling(t)
	intelWantAS(t, web, e.ctx, "10.5.0.1", 64005) // 冷启动：从库里加载
	if got, _ := web.IPIntelTable(e.ctx).Lookup(netip.MustParseAddr("10.5.0.1")); got.Name != "A-NET-5" {
		t.Fatalf("应是 A：%+v", got)
	}

	e.src.set(intelTSV(11, "B"), `"b"`)
	*e.clk = e.clk.Add(time.Hour)
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil { // worker 换了数据
		t.Fatal(err)
	}
	// web 的复核间隔还没到：仍用旧的
	*e.clk = e.clk.Add(-time.Hour + time.Minute)
	if got, _ := web.IPIntelTable(e.ctx).Lookup(netip.MustParseAddr("10.5.0.1")); got.Name != "A-NET-5" {
		t.Fatalf("间隔内不该重新加载：%+v", got)
	}
	// 过了间隔：换成新的
	*e.clk = e.clk.Add(ipIntelRecheck + time.Second)
	if got, _ := web.IPIntelTable(e.ctx).Lookup(netip.MustParseAddr("10.5.0.1")); got.Name != "B-NET-5" {
		t.Fatalf("过了间隔应跟上新数据：%+v", got)
	}
}

// 回滚：生效版损坏时退回上一版，并在状态里标出来；两版都坏则没有表，不崩。
func TestLoadIPIntelFallsBackToPreviousPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.src.set(intelTSV(11, "B"), `"b"`)
	*e.clk = e.clk.Add(time.Hour)
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}

	// 弄坏生效版（数据与校验和对不上）
	if err := e.exec(`UPDATE ip_intel_datasets SET data = '\x00' WHERE active`); err != nil {
		t.Fatal(err)
	}
	cold := e.sibling(t)
	if got, ok := cold.IPIntelTable(e.ctx).Lookup(netip.MustParseAddr("10.5.0.1")); !ok || got.Name != "A-NET-5" {
		t.Fatalf("应退回上一版 A：%+v %v", got, ok)
	}
	st, err := cold.IPIntelStatus(e.ctx)
	if err != nil || !st.Loaded || !st.FellBack {
		t.Fatalf("状态应标出已退回：%+v %v", st, err)
	}

	// 两版都坏
	if err := e.exec(`UPDATE ip_intel_datasets SET data = '\x00'`); err != nil {
		t.Fatal(err)
	}
	both := e.sibling(t)
	if both.IPIntelTable(e.ctx) != nil {
		t.Fatal("两版都坏应没有表")
	}
	if cls := both.ClassifySource(e.ctx, netip.MustParseAddr("10.5.0.1")); cls.Kind != ipintel.KindUnknown {
		t.Fatalf("没有表时应归为 unknown：%+v", cls)
	}
}

func TestClassifySourceUsesTablePG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	cls := e.svc.ClassifySource(e.ctx, netip.MustParseAddr("2001:db8::7")) // ALIBABA-CN-NET v6
	if cls.Kind != ipintel.KindDatacenter || cls.Confidence != ipintel.ConfHigh || cls.ASN != 65000 {
		t.Fatalf("阿里云段应是机房：%+v", cls)
	}
	if cls := e.svc.ClassifySource(e.ctx, netip.MustParseAddr("10.2.0.9")); cls.Kind != ipintel.KindUnknown || cls.ASN != 64002 {
		t.Fatalf("名字没线索的应是 unknown 但带 ASN：%+v", cls)
	}
}

func TestIPIntelStatusStalePG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	*e.clk = e.clk.Add(ipIntelStaleAfter + time.Minute)
	st, err := e.svc.IPIntelStatus(e.ctx)
	if err != nil || !st.Stale {
		t.Fatalf("超过 48 小时没成功应标过期：%+v %v", st, err)
	}
}

// 下载与解压后的大小都有上限：超了整份拒绝，旧数据不动（防 gzip 炸弹与被劫持的超大响应）。
func TestRefreshIPIntelSizeLimitsPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	oldDown, oldPlain := ipIntelMaxDownload, ipIntelMaxPlain
	t.Cleanup(func() { ipIntelMaxDownload, ipIntelMaxPlain = oldDown, oldPlain })

	e.src.set(intelTSV(30, "B"), `"big"`)
	ipIntelMaxDownload = 64 // 压缩后远大于 64 字节
	if changed, err := e.svc.RefreshIPIntel(e.ctx); changed || err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("下载超限应以「超过上限」失败，而不是读到半截数据后解析失败：%v %v", changed, err)
	}
	ipIntelMaxDownload = oldDown
	ipIntelMaxPlain = 128 // 解压后远大于 128 字节
	if changed, err := e.svc.RefreshIPIntel(e.ctx); changed || !errors.Is(err, ipintel.ErrBadData) {
		t.Fatalf("解压后超限应按坏数据拒绝：%v %v", changed, err)
	}
	intelWantAS(t, e.svc, e.ctx, "10.5.0.1", 64005)
	if total, _ := e.count(t); total != 1 {
		t.Fatalf("超限数据不该落库：%d", total)
	}
}

// 生效版本身是合法 gzip，但内容和记录的校验和对不上（被改过）：不能用，退回上一版。
func TestLoadIPIntelRejectsChecksumMismatchPG(t *testing.T) {
	e := newIntelEnv(t, intelTSV(10, "A"))
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.src.set(intelTSV(11, "B"), `"b"`)
	*e.clk = e.clk.Add(time.Hour)
	if _, err := e.svc.RefreshIPIntel(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(`UPDATE ip_intel_datasets SET data = ? WHERE active`, intelTSV(12, "TAMPERED")); err != nil {
		t.Fatal(err)
	}
	cold := e.sibling(t)
	got, ok := cold.IPIntelTable(e.ctx).Lookup(netip.MustParseAddr("10.5.0.1"))
	if !ok || got.Name != "A-NET-5" {
		t.Fatalf("校验和不符的生效版不能用，应退回 A：%+v %v", got, ok)
	}
	if st, _ := cold.IPIntelStatus(e.ctx); !st.FellBack {
		t.Fatalf("应标出已退回：%+v", st)
	}
}

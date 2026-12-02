package service

// geosite 域名表（geosite.go）拉取、校验、入库与跨进程加载的 PostgreSQL 集成测试。数据源用本地 httptest 服务，不碰外网。

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// geoSiteSrc 提供 /dlc.dat 与 /dlc.dat.sha256sum；badSum 为真时校验和故意写错。
type geoSiteSrc struct {
	mu      sync.Mutex
	dat     []byte
	badSum  bool
	datReqs atomic.Int32
	srv     *httptest.Server
}

func newGeoSiteSrc(t *testing.T, dat []byte) *geoSiteSrc {
	t.Helper()
	g := &geoSiteSrc{dat: dat}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		dat, bad := g.dat, g.badSum
		g.mu.Unlock()
		switch r.URL.Path {
		case "/dlc.dat":
			g.datReqs.Add(1)
			_, _ = w.Write(dat)
		case "/dlc.dat.sha256sum":
			sum := sha256.Sum256(dat)
			if bad {
				sum[0] ^= 0xff
			}
			_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  dlc.dat\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *geoSiteSrc) set(dat []byte, badSum bool) {
	g.mu.Lock()
	g.dat, g.badSum = dat, badSum
	g.mu.Unlock()
}

func TestGeoSiteRefreshPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := reqid.With(testkit.TxCtx(t, d), reqid.New())
	newSvc := func() *Service {
		s := New(repo.New(d), tx.NewManager(d), nil, nil)
		clk := time.Now().UTC().Truncate(time.Second)
		s.now = func() time.Time { return clk }
		return s
	}
	svc := newSvc()
	v1 := geoSiteDat(600)
	src := newGeoSiteSrc(t, v1)
	svc.UseGeoSiteSource(src.srv.URL+"/dlc.dat", src.srv.Client())

	// 首次：下载、入库、本进程立即可用
	if changed, err := svc.RefreshGeoSite(ctx); err != nil || !changed {
		t.Fatalf("首次刷新：changed=%v err=%v", changed, err)
	}
	meta, ok, err := svc.repo.ActiveIPIntelMeta(ctx, geoSiteSource)
	if err != nil || !ok || meta.Rows4 != 602 || meta.Rows6 != 605 {
		t.Fatalf("入库元数据不对：%+v ok=%v err=%v", meta, ok, err)
	}
	if _, err := svc.geoSiteRuleSet("google"); err != nil {
		t.Fatalf("刷新后本进程应可用：%v", err)
	}

	// 校验和没变：不下载
	if changed, err := svc.RefreshGeoSite(ctx); err != nil || changed || src.datReqs.Load() != 1 {
		t.Fatalf("没变不应下载：changed=%v err=%v 下载 %d 次", changed, err, src.datReqs.Load())
	}

	// 另一个进程（新 Service）：组装前同步库里的生效版
	other := newSvc()
	if _, err := other.geoSiteRuleSet("google"); err == nil {
		t.Fatal("同步前不应有数据")
	}
	other.syncGeoSite(ctx)
	if _, err := other.geoSiteRuleSet("google"); err != nil {
		t.Fatalf("同步后应可用：%v", err)
	}

	// 校验和不符：拒绝，旧数据不动，记失败
	src.set(geoSiteDat(700), true)
	if _, err := svc.RefreshGeoSite(ctx); err == nil || !strings.Contains(err.Error(), "校验和不符") {
		t.Fatalf("校验和不符应报错：%v", err)
	}
	st, ok, err := svc.repo.GetIPIntelStatus(ctx, geoSiteSource)
	if err != nil || !ok || st.ConsecutiveFailures != 1 {
		t.Fatalf("应记一次失败：%+v ok=%v err=%v", st, ok, err)
	}
	// 规模骤降（分类少于下限）：拒绝
	src.set(geoSiteDat(10), false)
	if _, err := svc.RefreshGeoSite(ctx); err == nil || !strings.Contains(err.Error(), "残缺") {
		t.Fatalf("分类太少应拒绝：%v", err)
	}
	// 不是 dlc.dat：拒绝
	src.set([]byte("not a protobuf at all"), false)
	if _, err := svc.RefreshGeoSite(ctx); err == nil {
		t.Fatal("坏数据应拒绝")
	}
	if cur, _, _ := svc.repo.ActiveIPIntelMeta(ctx, geoSiteSource); cur.SHA256 != meta.SHA256 {
		t.Fatal("失败后生效版应保持不变")
	}

	// 换新版：替换生效版，另一进程同步后跟着换
	v2 := geoSiteDat(650)
	src.set(v2, false)
	if changed, err := svc.RefreshGeoSite(ctx); err != nil || !changed {
		t.Fatalf("新版应替换：changed=%v err=%v", changed, err)
	}
	other.syncGeoSite(ctx)
	sum := sha256.Sum256(v2)
	if other.geoSite.sha != hex.EncodeToString(sum[:]) {
		t.Fatal("另一进程应同步到新版")
	}
	// 组装用的解析器：第一次遇到 geosite 才同步库里的数据
	third := newSvc()
	if _, err := third.ruleSetResolverFor(ctx)("geosite", "google"); err != nil {
		t.Fatalf("解析器应按需同步：%v", err)
	}
}

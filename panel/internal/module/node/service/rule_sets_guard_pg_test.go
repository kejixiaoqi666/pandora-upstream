package service

// geosite 域名表下载的各道闸（geosite.go）：分类数下限、缩水上限、跳转次数与 https、大小上限、读回校验和。
// 每道闸拒收时都要留着旧数据、记失败状态；数据是 protowire 现造的小 dlc.dat，分类名与域名都是虚构的。

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/geosite"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// sizedDLC 现造一份正好 cats 个分类、entries 条条目的 dlc.dat（fakeDLC 之外再加一个 pad 分类补足条目）。
func sizedDLC(t *testing.T, cats, entries int) []byte {
	t.Helper()
	b := fakeDLC(cats - 2)
	l, err := geosite.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	pad := entries - l.Entries()
	if pad < 1 {
		t.Fatalf("条目数 %d 太少（底子已有 %d 条）", entries, l.Entries())
	}
	var site []byte
	site = protowire.AppendTag(site, 1, protowire.BytesType)
	site = protowire.AppendString(site, "pad")
	for i := range pad {
		var d []byte
		d = protowire.AppendTag(d, 1, protowire.VarintType)
		d = protowire.AppendVarint(d, 2)
		d = protowire.AppendTag(d, 2, protowire.BytesType)
		d = protowire.AppendString(d, fmt.Sprintf("p%d.example", i))
		site = protowire.AppendTag(site, 2, protowire.BytesType)
		site = protowire.AppendBytes(site, d)
	}
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendBytes(b, site)
	if l, err = geosite.Parse(b); err != nil || l.Categories() != cats || l.Entries() != entries {
		t.Fatalf("现造的数据不对：%v", err)
	}
	return b
}

func TestGeoSiteRefreshGuardsPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	clk := time.Now().UTC().Truncate(time.Second)
	e.svc.now = func() time.Time { return clk }
	src := newGeoSiteSource(t, nil)
	e.svc.UseGeoSiteSource(src.srv.URL+"/latest/dlc.dat", src.srv.Client().Transport)
	e.svc.geoSite.maxDownload = 1 << 20
	sid := rtServer(t, ctx, e, "ready")
	nid := rtNode(t, ctx, e, sid, "active", 30447)
	if err := e.exec(ctx, `INSERT INTO node_routes (node_id, priority, sort_order, matcher, outbound_tag, enabled) VALUES (?, 10, 0, '{"geosite":["google"]}', 'block', true)`, nid); err != nil {
		t.Fatal(err)
	}
	active := func() repo.IPIntelDatasetMeta {
		t.Helper()
		metas, err := e.svc.repo.ListIPIntelMeta(ctx, geoSiteSource)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range metas {
			if m.Active {
				return m
			}
		}
		return repo.IPIntelDatasetMeta{}
	}
	accept := func(name string, dat []byte) {
		t.Helper()
		clk = clk.Add(geoSiteRefreshEvery + time.Minute)
		src.dat.Store(&dat)
		if changed, err := e.svc.RefreshGeoSite(ctx); !changed || err != nil {
			t.Fatalf("%s：应收下：%v %v", name, changed, err)
		}
	}
	reject := func(name string, dat []byte, wantErr string) string {
		t.Helper()
		before := active()
		st0, _, _ := e.svc.repo.GetIPIntelStatus(ctx, geoSiteSource)
		clk = clk.Add(geoSiteRefreshEvery + time.Minute)
		src.dat.Store(&dat)
		changed, err := e.svc.RefreshGeoSite(ctx)
		if changed || err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("%s：应拒收（错误含 %q）：%v %v", name, wantErr, changed, err)
		}
		if after := active(); after.ID != before.ID {
			t.Fatalf("%s：生效版不应换：%s → %s", name, before.ID, after.ID)
		}
		st, ok, _ := e.svc.repo.GetIPIntelStatus(ctx, geoSiteSource)
		if !ok || st.ConsecutiveFailures != st0.ConsecutiveFailures+1 || st.LastError == "" {
			t.Fatalf("%s：失败应记状态：%+v", name, st)
		}
		return st.LastError
	}

	// 分类数下限：499 拒、500 收（第一份就从边界上收）
	reject("499 个分类", sizedDLC(t, geoSiteMinCategories-1, 1000), "分类只有")
	// 还没有数据：组装配置暂缓，原因里带上次下载失败的原因（后台节点列表显示「暂缓下发」与它）
	fresh := New(e.svc.repo, e.svc.tx.(*tx.Manager), nil, nil)
	if _, err := fresh.ruleSetResolverFor(ctx)("geosite", "google"); !errors.Is(err, errRuleSetPending) || !strings.Contains(err.Error(), "上次下载失败：分类只有") {
		t.Fatalf("暂缓原因应带上次下载失败：%v", err)
	}
	if eff, af := configSkipState(configSkip{Hold: true, Reason: "暂缓下发：x"}, clk); eff != "pending" || af.Phase != "held" || af.Detail != "x" {
		t.Fatalf("暂缓在节点列表里应是 pending/held：%s %+v", eff, af)
	}
	accept("500 个分类", sizedDLC(t, geoSiteMinCategories, 1000))
	// 缩水上限：1000 → 699（缩 30.1%）拒，→ 700（正好三成）收
	reject("缩水 30.1%", sizedDLC(t, geoSiteMinCategories, 699), "缩水")
	accept("缩水 30%", sizedDLC(t, geoSiteMinCategories, 700))
	// 跳转：5 次收、6 次拒
	src.hops.Store(geoSiteMaxRedirects)
	accept("跳 5 次", sizedDLC(t, geoSiteMinCategories+1, 700))
	src.hops.Store(geoSiteMaxRedirects + 1)
	reject("跳 6 次", sizedDLC(t, geoSiteMinCategories+2, 700), "跳转")
	src.hops.Store(2)
	// 跳到 http：拒，且记下的错误里不带跳转地址的签名查询串
	plain := httptest.NewServer(src.srv.Config.Handler)
	t.Cleanup(plain.Close)
	src.plainTo.Store(&plain.URL)
	if le := reject("跳到 http", sizedDLC(t, geoSiteMinCategories+2, 700), "跳转"); strings.Contains(le, "fake-signature") {
		t.Fatalf("last_error 不应带签名查询串：%s", le)
	}
	src.plainTo.Store(nil)
	// 大小上限（测试注入 1 MiB，生产 16 MiB）：解析得了、校验和也对，只超上限（顶层未知字段塞满）
	big := sizedDLC(t, geoSiteMinCategories+2, 700)
	big = protowire.AppendTag(big, 15, protowire.BytesType)
	big = protowire.AppendBytes(big, make([]byte, e.svc.geoSite.maxDownload))
	if _, err := geosite.Parse(big); err != nil {
		t.Fatalf("超大数据应仍能解析（只让大小上限拦）：%v", err)
	}
	reject("超上限", big, "上限")

	// 读回：生效版的存档被换成另一份合法数据（摘要对不上），别的进程应退回上一版，不用被换的
	cur := active()
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(sizedDLC(t, geoSiteMinCategories+100, 700))
	_ = zw.Close()
	if err := e.exec(ctx, `UPDATE ip_intel_datasets SET data = ? WHERE id = ?`, gz.Bytes(), cur.ID); err != nil {
		t.Fatal(err)
	}
	other := New(e.svc.repo, e.svc.tx.(*tx.Manager), nil, nil)
	resolve := other.ruleSetResolverFor(ctx)
	// 生效版（跳 5 次那份）有 cat%d=分类数-3，上一版（缩水 30% 那份）没有；被换进去的数据也有
	newest := fmt.Sprintf("cat%d", geoSiteMinCategories+1-3)
	if _, err := resolve("geosite", newest); err == nil || !strings.Contains(err.Error(), "没有") {
		t.Fatalf("摘要对不上应退回上一版（没有 %s）：%v", newest, err)
	}
	if _, err := resolve("geosite", "google"); err != nil {
		t.Fatalf("上一版应可用：%v", err)
	}
}

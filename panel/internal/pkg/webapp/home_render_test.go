package webapp

import (
	"strings"
	"testing"
)

// 首页改版（2026-11-09）的几处约定：标题、套餐折叠、覆盖地区与下载 App 的清洗。

func TestRenderHomeTitleFallsBackToSiteName(t *testing.T) {
	h := sampleHome()
	h.Tagline = ""
	out := renderHome(sanitizeHome(h))
	if !strings.Contains(out, `<h1 id="ph-title" class="ph-title">夜海加速</h1>`) {
		t.Fatalf("没有标语时标题应是站点名:\n%s", out)
	}
}

func TestRenderHomeFoldsPlansAfterThree(t *testing.T) {
	h := sampleHome()
	h.Plans = []HomePlan{
		{Name: "甲", Kind: "按时间", Price: "¥1"},
		{Name: "乙", Kind: "按时间", Price: "¥2"},
		{Name: "丙", Kind: "按时间", Price: "¥3"},
		{Name: "丁", Kind: "一次性", Price: "¥4", Badge: "推荐"},
		{Name: "戊", Kind: "一次性", Price: "¥5"},
	}
	out := renderHome(sanitizeHome(h))
	assertNoActiveContent(t, out)
	more := strings.Index(out, `<details class="ph-more">`)
	if more < 0 || !strings.Contains(out, "查看全部 5 个套餐") {
		t.Fatalf("超过 3 个套餐应折叠其余:\n%s", out)
	}
	// 推荐的排到最前；露出的是 丁 甲 乙，丙 戊 在折叠里
	for name, folded := range map[string]bool{"丁": false, "甲": false, "乙": false, "丙": true, "戊": true} {
		i := strings.Index(out, `aria-label="购买`+name+`"`)
		if i < 0 || (i > more) != folded {
			t.Fatalf("%s 的位置不对（折叠=%v）", name, folded)
		}
	}
	if strings.Index(out, `aria-label="购买丁"`) > strings.Index(out, `aria-label="购买甲"`) {
		t.Fatal("推荐套餐应排在最前")
	}

	h.Plans = h.Plans[:3]
	if out := renderHome(sanitizeHome(h)); strings.Contains(out, "ph-more") {
		t.Fatal("3 个以内不出折叠")
	}
}

func TestRenderHomeRegionsAndApps(t *testing.T) {
	h := sampleHome()
	h.Regions = []HomeRegion{
		{Code: "hk", Name: "中国香港", Nodes: 3},
		{Code: "JP", Name: "日本", Nodes: 2},
		{Code: "X1", Name: "坏代码", Nodes: 1},
		{Code: "US", Name: "", Nodes: 1},
		{Code: "SG", Name: "新加坡", Nodes: 0},
	}
	h.Apps = []HomeApp{
		{Platform: "安卓", Name: "Clash Meta", URL: "https://example.invalid/a"},
		{Platform: "安卓", Name: "坏的", URL: "javascript:alert(1)"},
		{Platform: "安卓", Name: "明文", URL: "http://example.invalid/b"},
		{Platform: "Windows", Name: "Clash Verge", URL: "https://example.invalid/c"},
	}
	san := sanitizeHome(h)
	if len(san.Regions) != 2 || san.Regions[0].Code != "HK" || len(san.Apps) != 2 {
		t.Fatalf("清洗结果不对: %+v %+v", san.Regions, san.Apps)
	}
	out := renderHome(san)
	assertNoActiveContent(t, out)
	for _, want := range []string{
		"覆盖 2 个地区", `<span class="ph-cc">HK</span>`, "3 个节点", "2 个地区 5 个节点", "已连接 · 中国香港",
		`href="https://example.invalid/a"`, `rel="noopener noreferrer"`, `<h3 class="ph-h3">安卓</h3>`, `<h3 class="ph-h3">Windows</h3>`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "javascript:") || strings.Contains(out, "http://example") {
		t.Fatal("不合规的下载地址不应出现")
	}

	h.Regions, h.Apps = nil, nil
	out = renderHome(sanitizeHome(h))
	if strings.Contains(out, "ph-regions") || strings.Contains(out, "ph-apps") || strings.Contains(out, "个地区") {
		t.Fatal("没有地区与下载时不出这两节")
	}
}

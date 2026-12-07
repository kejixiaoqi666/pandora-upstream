package webapp

import (
	"strings"
	"testing"
)

// 首页（展示稿定稿版）的几处约定：标题、套餐折叠与价签、覆盖地区的排序与长度条档位、下载 App 的页签与清洗、空节不出。

func TestRenderHomeTitleFallsBackToSiteName(t *testing.T) {
	h := sampleHome()
	h.Tagline = ""
	out := renderHome(sanitizeHome(h))
	if !strings.Contains(out, `>夜海加速</h1>`) {
		t.Fatalf("没有标语时标题应是站点名:\n%s", out)
	}
}

func TestRenderHomeTitleEndColored(t *testing.T) {
	for _, c := range []struct{ tagline, want string }{
		{"安静地连上。", `>安静地连上<span class="ph-title-end text-brand">。</span></h1>`},
		{"Stay online.", `>Stay online<span class="ph-title-end text-brand">.</span></h1>`},
		{"中间。不拆", `>中间。不拆</h1>`},
		{"。", `>。</h1>`},
	} {
		h := sampleHome()
		h.Tagline = c.tagline
		if out := renderHome(sanitizeHome(h)); !strings.Contains(out, c.want) {
			t.Fatalf("标语 %q 应渲染出 %q:\n%s", c.tagline, c.want, out)
		}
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
	more := strings.Index(out, `<details class="ph-more`)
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
	// 首屏产品卡与价格面板都用排在最前的那张套餐
	if textIn(out, "ph-pc-name") != "丁" || !strings.HasPrefix(textIn(out, "ph-offer-k"), "丁 · ") {
		t.Fatalf("首屏产品卡与价格面板应是推荐套餐:\n%s", out)
	}

	h.Plans = h.Plans[:3]
	if out := renderHome(sanitizeHome(h)); strings.Contains(out, "ph-more") {
		t.Fatal("3 个以内不出折叠")
	}
}

func TestHomePlanViewSplitsPrice(t *testing.T) {
	cases := []struct{ price, cur, amt, per string }{
		{"¥12.00 / 月", "¥", "12.00", "/ 月"},
		{"¥1,088.00", "¥", "1,088.00", ""},
		{"免费", "", "免费", ""},
	}
	for _, c := range cases {
		v := homePlanViewOf(HomePlan{Price: c.price, Usage: "每期 100G · 3 台设备 · "})
		if v.Cur != c.cur || v.Amt != c.amt || v.Per != c.per {
			t.Fatalf("%q 拆成 %q %q %q", c.price, v.Cur, v.Amt, v.Per)
		}
		if len(v.Facts) != 2 || v.Facts[0] != "每期 100G" || v.Facts[1] != "3 台设备" {
			t.Fatalf("用量拆分不对: %q", v.Facts)
		}
	}
}

func TestRenderHomeRegionsAndApps(t *testing.T) {
	h := sampleHome()
	h.Regions = []HomeRegion{
		{Code: "jp", Name: "日本", Nodes: 7},
		{Code: "HK", Name: "中国香港", Nodes: 9},
		{Code: "X1", Name: "坏代码", Nodes: 1},
		{Code: "US", Name: "", Nodes: 1},
		{Code: "SG", Name: "新加坡", Nodes: 0},
		{Code: "DE", Name: "德国", Nodes: 1},
	}
	h.Apps = []HomeApp{
		{Platform: "安卓", Name: "Clash Meta", URL: "https://example.invalid/a"},
		{Platform: "安卓", Name: "坏的", URL: "javascript:alert(1)"},
		{Platform: "安卓", Name: "明文", URL: "http://example.invalid/b"},
		{Platform: "Windows", Name: "Clash Verge", URL: "https://example.invalid/c"},
		{Platform: "安卓", Name: "备选", URL: "https://example.invalid/d"},
		{Platform: "iPhone / iPad", Name: "Shadowrocket", URL: "https://example.invalid/e"},
	}
	san := sanitizeHome(h)
	if len(san.Regions) != 3 || san.Regions[0].Code != "JP" || len(san.Apps) != 4 {
		t.Fatalf("清洗结果不对: %+v %+v", san.Regions, san.Apps)
	}
	out := renderHome(san)
	assertNoActiveContent(t, out)
	for _, want := range []string{
		`href="#ph-regions">覆盖地区</a>`, `href="#ph-apps">下载 App</a>`,
		">17</strong> 个节点在线 · 覆盖 3 个地区", `Clash Meta <span class="text-muted-foreground">· 安卓</span>`,
		`>HK</span>`, "9 个节点",
		`href="https://example.invalid/a"`, `rel="noopener noreferrer"`,
		`data-tabs="3"`, `data-os="ios" checked`, `data-os="android"`, `data-os="win"`,
		"去下载 Shadowrocket", "也可以用：", `href="https://example.invalid/d"`, "回到 Clash Meta，打开开关就能用",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "javascript:") || strings.Contains(out, "http://example") {
		t.Fatal("不合规的下载地址不应出现")
	}
	// 地区按节点数从多到少；页签按 iPhone、Android、Windows 的固定顺序
	if !inOrder(out, `>HK</span>`, `>JP</span>`, `>DE</span>`) {
		t.Fatal("地区应按节点数从多到少排")
	}
	if !inOrder(out, `>iPhone</label>`, `>Android</label>`, `>Windows</label>`) {
		t.Fatalf("设备页签顺序不对:\n%s", out)
	}
	// 长度条：9 → 满格，7/9 → 0.78 向上取整到 8 档，1/9 → 至少 1 档
	if !inOrder(out, `ph-w-10"></span>`, `ph-w-8"></span>`, `ph-w-2"></span>`) {
		t.Fatalf("长度条档位不对:\n%s", out)
	}

	h.Regions, h.Apps = nil, nil
	out = renderHome(sanitizeHome(h))
	for _, absent := range []string{"ph-regions", "ph-apps", "个地区", "ph-live", "ph-pc-apps", "ph-os"} {
		if strings.Contains(out, absent) {
			t.Fatalf("没有地区与下载时不应出现 %q", absent)
		}
	}
}

func TestHomeBarStep(t *testing.T) {
	for _, c := range []struct{ n, most, want int }{
		{9, 9, 10}, {7, 9, 8}, {5, 9, 6}, {1, 9, 2}, {1, 100, 1}, {10, 100, 1}, {11, 100, 2}, {0, 9, 1}, {3, 0, 1},
	} {
		if got := homeBarStep(c.n, c.most); got != c.want {
			t.Fatalf("homeBarStep(%d, %d) = %d, want %d", c.n, c.most, got, c.want)
		}
	}
}

func TestRenderHomeEmptySectionsOmitted(t *testing.T) {
	out := renderHome(sanitizeHome(Home{SiteName: "夜海加速", Signup: SignupOpen}))
	assertNoActiveContent(t, out)
	for _, absent := range []string{"ph-plans", "ph-regions", "ph-apps", "ph-faq", "ph-offer", `href="#ph-`} {
		if strings.Contains(out, absent) {
			t.Fatalf("只有站点名时不应出现 %q:\n%s", absent, out)
		}
	}
	if textIn(out, "ph-pc-name") != "我的套餐" {
		t.Fatal("没有套餐时首屏产品卡应写「我的套餐」")
	}
	for _, want := range []string{`>夜海加速</h1>`, "三步就能用上。"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

// textIn 返回第一个带 cls 钩子类的元素开标签后面、下一个标签之前的文字。
func textIn(s, cls string) string {
	i := strings.Index(s, cls)
	if i < 0 {
		return ""
	}
	j := strings.Index(s[i:], ">")
	if j < 0 {
		return ""
	}
	rest := s[i+j+1:]
	if k := strings.Index(rest, "<"); k >= 0 {
		return rest[:k]
	}
	return rest
}

func inOrder(s string, parts ...string) bool {
	at := 0
	for _, p := range parts {
		i := strings.Index(s[at:], p)
		if i < 0 {
			return false
		}
		at += i + len(p)
	}
	return true
}

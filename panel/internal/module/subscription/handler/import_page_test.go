package handler

import (
	"encoding/json"
	"strings"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/service"
)

const (
	chromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/126.0 Safari/537.36"
	iosUA    = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148"
)

func TestWantsImportPage(t *testing.T) {
	cases := []struct {
		name                   string
		accept, ua, dest, mode string
		want                   bool
	}{
		{"浏览器导航", "text/html,*/*", chromeUA, "document", "navigate", true},
		{"没有 Fetch 元数据但接受 html", "text/html", chromeUA, "", "", true},
		{"Clash 客户端", "*/*", "clash-verge/v2.0.3", "", "", false},
		{"Shadowrocket 即使带 Mozilla", "text/html", "Mozilla/5.0 Shadowrocket/2.2", "", "", false},
		{"脚本", "*/*", "curl/8.4.0", "", "", false},
		{"空 UA", "text/html", "", "", "", false},
		{"fetch 请求", "*/*", chromeUA, "empty", "cors", false},
	}
	for _, c := range cases {
		if got := wantsImportPage(c.accept, c.ua, c.dest, c.mode); got != c.want {
			t.Errorf("%s：应为 %v", c.name, c.want)
		}
	}
}

func TestImportDevice(t *testing.T) {
	for ua, want := range map[string]string{iosUA: "ios", chromeUA: "windows", "Mozilla/5.0 (Linux; Android 14)": "android", "Mozilla/5.0 (Macintosh; Intel Mac OS X)": "mac", "x": "other"} {
		if got := importDevice(ua); got != want {
			t.Errorf("%q：应为 %s，得到 %s", ua, want, got)
		}
	}
}

// 夹具：与前端构建出的 import.html 同形（数据一处、nonce 多处）
const importShellFixture = `<html><head><style nonce="__NONCE__">a{}</style></head><body>` +
	`<script type="application/json" id="import-data">__IMPORT_DATA__</script><script type="module" nonce="__NONCE__">x()</script></body></html>`

// dataOf 取出页面里的数据块并按前端的键名解开
func dataOf(t *testing.T, page string) map[string]any {
	t.Helper()
	_, rest, ok := strings.Cut(page, `id="import-data">`)
	raw, _, ok2 := strings.Cut(rest, "</script>")
	if !ok || !ok2 {
		t.Fatalf("页面里找不到数据块：%s", page)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("数据块不是 JSON：%v\n%s", err, raw)
	}
	return m
}

func TestRenderImportPage(t *testing.T) {
	// 站点名里带 </script> 与占位字样：数据块不能被提前闭合，换进去的占位字样也不能再被换成 nonce
	v := service.ImportView{
		SiteName: `站点</script><script>alert(1)</script>__NONCE__`, ProfileName: "站点 · 年付", PlanName: "年付",
		Link: `https://sub.example.test/0123456789ab/abcdefghijklmnop?x=1&y="2"`, Used: 5 << 30, Total: 10 << 30, TimeLeft: 0.25, ExpireText: "2027-01-02",
		Expired: true, RenewURL: "https://example.test/#/checkout?renew=x", TelegramURL: "https://t.me/+AbCd_12", TelegramLabel: "进群领教程", ShopRenewURL: "https://shop.example.com/r?a=1&b=2", DaysLeft: 3,
		Tagline: "稳定好用", Intro: "售后找店铺客服\n</script>换手机重新添加",
	}
	out, err := renderImportPage([]byte(importShellFixture), v, "NONCE123")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Count(s, "</script>") != 2 || strings.Contains(s, "<script>alert") {
		t.Fatalf("数据把脚本块提前闭合了：%s", s)
	}
	if strings.Count(s, `nonce="NONCE123"`) != 2 || strings.Contains(s, "__IMPORT_DATA__") {
		t.Fatalf("占位没换干净：%s", s)
	}
	d := dataOf(t, s)
	want := map[string]any{
		"title": v.SiteName, "plan": "年付", "profile": "站点 · 年付", "link": v.Link, "used": float64(5 << 30), "total": float64(10 << 30), "time_left": 0.25,
		"expire_text": "2027-01-02", "expired": true, "pending": false, "paused": false, "renew_url": v.RenewURL, "shortlink_url": "", "telegram_url": v.TelegramURL,
		"telegram_label": v.TelegramLabel, "shop_renew_url": v.ShopRenewURL, "days_left": float64(3),
		"tagline": v.Tagline, "intro": v.Intro,
	}
	if got, ok := d["downloads"].([]any); !ok || len(got) != 0 {
		t.Errorf("没填下载地址时 downloads 应为空数组，得到 %#v", d["downloads"])
	}
	delete(d, "downloads")
	for k, w := range want {
		if d[k] != w {
			t.Errorf("%s = %#v，应为 %#v", k, d[k], w)
		}
	}
	if len(d) != len(want) {
		t.Errorf("数据多了键：%v", d)
	}
}

// 页面标题：有订阅备注用备注，没有才用站点名（分销是品牌名）。
func TestRenderImportPageTitle(t *testing.T) {
	v := service.ImportView{SiteName: "示例云", Link: "https://sub.example.test/0123456789ab/abcdefghijklmnop"}
	out, _ := renderImportPage([]byte(importShellFixture), v, "N")
	if got := dataOf(t, string(out))["title"]; got != "示例云" {
		t.Fatalf("没备注应用站点名，得到 %v", got)
	}
	v.Label = "妈妈的 iPad"
	out, _ = renderImportPage([]byte(importShellFixture), v, "N")
	if got := dataOf(t, string(out))["title"]; got != "妈妈的 iPad" {
		t.Fatalf("有备注应用备注，得到 %v", got)
	}
}

// 后台「客户端下载」：填了的原样下发；非 https、带用户名密码、解析不了的不下发（页面会把它变成链接）
func TestRenderImportPageDownloads(t *testing.T) {
	v := service.ImportView{SiteName: "示例云", Link: "https://sub.example.test/0123456789ab/abcdefghijklmnop", Downloads: []settingssvc.DownloadApp{
		{Platform: "android", Name: "Hiddify", URL: "https://mirror.example.test/hiddify.apk"},
		{Platform: "ios", Name: "Stash", URL: "http://mirror.example.test/stash"},
		{Platform: "mac", Name: "Stash", URL: "javascript:alert(1)"},
		{Platform: "windows", Name: "v2rayN", URL: "https://u:p@mirror.example.test/v.zip"},
		{Platform: "windows", Name: "坏的", URL: "https://%zz"},
	}}
	out, err := renderImportPage([]byte(importShellFixture), v, "N")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(dataOf(t, string(out))["downloads"])
	if want := `[{"name":"Hiddify","platform":"android","url":"https://mirror.example.test/hiddify.apk"}]`; string(got) != want {
		t.Fatalf("downloads = %s，应为 %s", got, want)
	}
}

func TestCheckImportShell(t *testing.T) {
	if err := checkImportShell([]byte(importShellFixture)); err != nil {
		t.Fatalf("同形的页面应能用：%v", err)
	}
	bad := map[string]string{
		"没有数据占位":   strings.Replace(importShellFixture, "__IMPORT_DATA__", "", 1),
		"两处数据占位":   importShellFixture + "__IMPORT_DATA__",
		"没有 nonce": strings.ReplaceAll(importShellFixture, "__NONCE__", "x"),
		"引外部脚本":    importShellFixture + `<script type="module" src="./assets/a.js"></script>`,
		"引外部样式":    importShellFixture + `<link rel="stylesheet" href="./assets/a.css">`,
		"仓库里的占位产物": `<meta name="pandora-placeholder" content="unbuilt" />`,
	}
	for name, shell := range bad {
		if checkImportShell([]byte(shell)) == nil {
			t.Errorf("%s：应拒绝", name)
		}
	}
	var h Handler
	if h.UseImportPage(nil) == nil || h.importShell != nil {
		t.Error("没构建时不该接上导入页")
	}
}

func TestImportPageCSP(t *testing.T) {
	csp := importPageCSP("abc")
	for _, want := range []string{"default-src 'none'", "img-src data:", "script-src 'nonce-abc'", "style-src 'nonce-abc'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP 缺 %q：%s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe") {
		t.Errorf("CSP 不该放宽：%s", csp)
	}
}

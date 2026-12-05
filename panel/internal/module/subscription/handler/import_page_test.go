package handler

import (
	"regexp"
	"strings"
	"testing"
	"time"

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

// 「一键加入 TG 群」：有群链接才出那张卡，链接放进 href（html/template 把 + 写成 &#43;，浏览器解码回原样）。
func TestRenderImportPageTelegram(t *testing.T) {
	v := service.ImportView{SiteName: "示例云", PlanName: "小杯80G", Link: "https://sub.example.test/pfx/abcdefghijklmnop", ExpireText: "2027-01-02"}
	out, err := renderImportPage(v, "N")
	if err != nil || strings.Contains(string(out), "加入 Telegram 群") {
		t.Fatalf("没填群链接不应出加群卡: %v", err)
	}
	v.TelegramURL = "https://t.me/+AbCd_12"
	out, _ = renderImportPage(v, "N")
	s := string(out)
	if !strings.Contains(s, "加入 Telegram 群") || !strings.Contains(s, `href="https://t.me/&#43;AbCd_12"`) || !strings.Contains(s, `rel="noopener noreferrer"`) {
		t.Fatal("填了群链接应出加群卡并链到它")
	}
}

// 页面大标题：有订阅备注显示备注，没有才显示站点名。
func TestRenderImportPageHeading(t *testing.T) {
	v := service.ImportView{SiteName: "示例云", PlanName: "小杯80G", Link: "https://sub.example.test/pfx/abcdefghijklmnop", Total: 1 << 30, ExpireText: "2027-01-02"}
	out, err := renderImportPage(v, "N")
	if err != nil || !strings.Contains(string(out), "<h1>示例云</h1>") {
		t.Fatalf("没备注应显示站点名: %v", err)
	}
	v.Label = "妈妈的 iPad"
	out, _ = renderImportPage(v, "N")
	s := string(out)
	if !strings.Contains(s, "<h1>妈妈的 iPad</h1>") || strings.Contains(s, "<h1>示例云</h1>") {
		t.Fatal("有备注应只显示备注")
	}
}

func TestRenderImportPage(t *testing.T) {
	v := service.ImportView{
		SiteName: `站点<script>alert(1)</script>`, ProfileName: "站点 · 手机", PlanName: "年付",
		Link: "https://sub.example.test/pfx/abcdefghijklmnop?x=1&y=\"2\"", SiteURL: "https://example.test",
		Used: 5 << 30, Total: 10 << 30, Expire: time.Now(), ExpireText: "2027-01-02",
	}
	out, err := renderImportPage(v, "NONCE123")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "<script>alert(1)") {
		t.Fatal("站点名没有转义")
	}
	for _, want := range []string{`nonce="NONCE123"`, `data-pct="50"`, "2027-01-02", "&amp;y=&#34;2&#34;"} {
		if !strings.Contains(s, want) {
			t.Errorf("页面缺 %q", want)
		}
	}
	// iOS 上 clash:// 被星拓等抢走，Clash Mi 在 iOS 用自己独有的 clashmi://
	if !strings.Contains(s, "(k==='ios'?'clashmi':'clash')+'://install-config") {
		t.Error("Clash Mi 在 iOS 应走 clashmi://")
	}
	if strings.Contains(s, "去续费") {
		t.Error("没过期不该有续费入口")
	}
	v.Expired, v.RenewURL = true, "https://example.test/#/checkout?renew=x"
	out, _ = renderImportPage(v, "N")
	if !strings.Contains(string(out), "去续费") {
		t.Error("过期应有续费入口")
	}
	v.Total, v.Expired = 0, false
	out, _ = renderImportPage(v, "N")
	if !strings.Contains(string(out), "不限量") {
		t.Error("不限量应写明")
	}
}

// 短链转换提示：后台填了网址才显示，新窗口打开且不带来源（订阅链接里有令牌）
func TestRenderImportPageShortlink(t *testing.T) {
	v := service.ImportView{SiteName: "站点", Link: "https://sub.example.test/pfx/abcdefghijklmnop"}
	out, err := renderImportPage(v, "N")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "打开短链转换") {
		t.Fatal("没填网址不该显示短链提示")
	}
	v.ShortlinkURL = "https://short.example.test/"
	out, _ = renderImportPage(v, "N")
	s := string(out)
	for _, want := range []string{"一键导入失败", `href="https://short.example.test/"`, `rel="noopener noreferrer"`, `target="_blank"`, "打开短链转换"} {
		if !strings.Contains(s, want) {
			t.Errorf("页面缺 %q", want)
		}
	}
}

// 图标：页面里引用的每个 #i-xxx 都要在内联的 symbol 里定义（CSP 不放外部资源）
func TestRenderImportPageIconsDefined(t *testing.T) {
	out, err := renderImportPage(service.ImportView{SiteName: "站点", Link: "https://sub.example.test/pfx/abcdefghijklmnop", ShortlinkURL: "https://short.example.test/"}, "N")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	used := regexp.MustCompile(`#i-([a-z]+)`).FindAllStringSubmatch(s, -1)
	if len(used) < 8 {
		t.Fatalf("图标引用太少：%d", len(used))
	}
	for _, m := range used {
		if !strings.Contains(s, `<symbol id="i-`+m[1]+`"`) {
			t.Errorf("图标 i-%s 没定义", m[1])
		}
	}
}

// 客户端图标：APP 里每个客户端都有官方图标（嵌入的 data: WebP），CSP 只多放行 data: 图片。
func TestRenderImportPageAppIcons(t *testing.T) {
	out, err := renderImportPage(service.ImportView{SiteName: "站点", Link: "https://sub.example.test/pfx/abcdefghijklmnop"}, "N")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "default-src 'none'; img-src data:;") {
		t.Error("CSP 应只多放行 data: 图片")
	}
	keys := regexp.MustCompile(`(?m)^ '([a-z-]+)':\{n:`).FindAllStringSubmatch(s, -1)
	if len(keys) < 8 {
		t.Fatalf("APP 客户端太少：%d", len(keys))
	}
	for _, k := range keys {
		if !strings.Contains(s, ".av.ic-"+k[1]+"{background:url(data:image/webp;base64,") {
			t.Errorf("客户端 %s 没有图标", k[1])
		}
	}
}

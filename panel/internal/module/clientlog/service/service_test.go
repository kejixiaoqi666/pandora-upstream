package service

import (
	"context"
	"strings"
	"testing"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// 一条带满各种秘密的上报：记进日志后，任何一个秘密都不能出现在任何字段里，可读的报错原文要留下。
func TestRecordScrubsSecrets(t *testing.T) {
	// 令牌都是重复片段拼成的虚构值，形状与真令牌相同（base64url、22 字符以上）
	var (
		subToken   = strings.Repeat("Zk3p", 5)   // 订阅路径的随机段
		subToken2  = strings.Repeat("hQwE", 6)   // 没有数字的 base64url 令牌
		quickToken = strings.Repeat("aB3d_E", 5) // 快捷登录令牌
		lowerToken = strings.Repeat("qwerty", 7) // 全小写的 42 位令牌形状值
	)
	const (
		adminPath = "s3cr3t-admin-pr3fix"
		email     = "alice.w@example.test"
		jwt       = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.c2lnbmF0dXJlX2hlcmU"
		phone     = "13812345678"
		mailCode  = "k9F2" // 短值：只能靠键名规则抹掉
		hint      = "hintval"
		encEmail  = "bob%40example.test"
	)
	core, logs := observer.New(zap.WarnLevel)
	ctx := plog.With(context.Background(), zap.New(core))
	ctx = reqmeta.With(ctx, reqmeta.Meta{UserAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/108.0.5359.95 Safari/537.36 QIHU 360SE"})

	New().Record(ctx, Report{
		App:    "admin",
		Source: "screen",
		Name:   "TypeError",
		Message: "Cannot read properties of undefined (reading 'plan') at https://panel.example.test/" + adminPath + "/assets/index-Bq3x.js?v=1#x " +
			"for " + email + " token=" + mailCode + " Bearer " + jwt + " 手机 " + phone + " sub https://sub.example.test/" + subToken + "/" + subToken2 +
			" rel ./me?hint=" + hint + " enc " + encEmail + " id " + lowerToken,
		Stack: "TypeError: x\n    at Orders (https://panel.example.test/" + adminPath + "/assets/Orders-C1d2.js:12:34)\n" +
			"    at g (https://sub.example.test/x/" + lowerToken + ":1:2)\n" +
			"    at chrome-extension://abcdefghijklmnopabcdefghijklmnop/inject.js:1:2\n" + strings.Repeat("    at f (a.js:1:1)\n", 30),
		Page: "#/quick-login/" + quickToken + "?next=/orders",
	})

	all := logs.All()
	if len(all) != 1 || all[0].Message != LogMessage {
		t.Fatalf("应写一条 %q，实际 %+v", LogMessage, all)
	}
	f := all[0].ContextMap()
	for _, secret := range []string{subToken, subToken2, quickToken, lowerToken, adminPath, email, jwt, "eyJ", phone, "=" + mailCode, hint, encEmail, "bob", "panel.example.test", "sub.example.test", "?v=1", "next="} {
		for k, v := range f {
			if s, _ := v.(string); strings.Contains(s, secret) {
				t.Errorf("字段 %s 泄露了 %q：%s", k, secret, s)
			}
		}
	}
	msg := f["message"].(string)
	for _, keep := range []string{"Cannot read properties of undefined (reading 'plan')", "index-Bq3x.js", "[email]", "[jwt]", "[phone]", "手机"} {
		if !strings.Contains(msg, keep) {
			t.Errorf("message 应保留 %q：%s", keep, msg)
		}
	}
	if got := f["page"]; got != "/quick-login/:x" {
		t.Errorf("page = %q，想要 /quick-login/:x", got)
	}
	stack := f["stack"].(string)
	if n := strings.Count(stack, "\n") + 1; n != maxStackLines {
		t.Errorf("stack 应截到 %d 行，实际 %d", maxStackLines, n)
	}
	if !strings.Contains(stack, "at Orders (Orders-C1d2.js:12:34)") || !strings.Contains(stack, "inject.js:1:2") {
		t.Errorf("stack 的帧应只留文件名与行列：%s", stack)
	}
	if strings.Contains(stack, lowerToken) || !strings.Contains(stack, "at g ([https])") {
		t.Errorf("最后一段不是脚本文件名的 URL 只留协议：%s", stack)
	}
	if f["app"] != "admin" || f["source"] != "screen" || f["browser"] != "360" || f["engine"] != "chromium 108" || f["os"] != "windows" || f["ua"] != nil {
		t.Errorf("归类字段不对：%v", f)
	}
}

// 不是随机串的长词（驼峰标识符、短横线词、数字少的哈希文件名）原样保留，否则报错无法按消息归类。
func TestScrubKeepsOrdinaryWords(t *testing.T) {
	for _, s := range []string{
		"ResizeObserver loop completed with undelivered notifications.",
		"ResizeObserverLoopCompletedWithUndeliveredNotifications",
		"Failed to execute 'removeChild' on 'Node': The node to be removed is not a child of this node.",
		"pandora-stale-reload",
		"Minified React error #418",
		"页面加载失败，请检查网络",
	} {
		if got := Scrub(s, 300); got != s {
			t.Errorf("Scrub(%q) = %q，不应改动", s, got)
		}
	}
	if got := Scrub(strings.Repeat("长", 400), 300); len([]rune(got)) != 300 || !strings.HasSuffix(got, "…") {
		t.Errorf("超长应截到 300 字并带省略号，实际 %d 字", len([]rune(got)))
	}
}

func TestPage(t *testing.T) {
	for in, want := range map[string]string{
		"":         "/",
		"#/":       "/",
		"#/orders": "/orders",
		"#/orders/9f1c2d3e-aaaa-4bbb-8ccc-0123456789ab": "/orders/:x",
		"#/mail-login/q8Zr_w2Kd-PL0x7Vn3Yt?x=1":         "/mail-login/:x",
		"#/subs/12?tab=nodes":                           "/subs/:x",
		"/users/Alice/edit":                             "/users/:x/:x",
		"#/abcdefghijklmnopqrst":                        "/:x", // 20 位小写，像令牌或路径前缀
		"#/password-reset/x":                            "/password-reset/:x",
	} {
		if got := Page(in); got != want {
			t.Errorf("Page(%q) = %q，想要 %q", in, got, want)
		}
	}
}

func TestClassifyBrowser(t *testing.T) {
	for _, c := range []struct{ ua, family, engine, os string }{
		{"Mozilla/5.0 (Windows NT 10.0; WOW64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/86.0.4240.198 Safari/537.36 QIHU 360EE", "360", "chromium 86", "windows"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/94.0.4606.71 Safari/537.36 Core/1.94.202.400 QQBrowser/11.9.5355.400", "qq", "chromium 94", "windows"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/86.0.4240.198 Safari/537.36 SE 2.X MetaSr 1.0", "sogou", "chromium 86", "windows"},
		{"Mozilla/5.0 (Linux; Android 12; V2134A Build/SP1A.210812.003; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/101.0.4951.74 Mobile Safari/537.36 MQQBrowser/6.2 TBS/046613 MicroMessenger/8.0.47.2560(0x28002F30) Process/toolsmp WeChat/arm64 Weixin NetType/WIFI Language/zh_CN ABI/arm64", "wechat", "chromium 101", "android"},
		{"Mozilla/5.0 (Linux; U; Android 13; zh-CN; 22081212C Build/TKQ1.220829.002) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/100.0.4896.58 UCBrowser/16.4.5.1300 Mobile Safari/537.36", "uc", "chromium 100", "android"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1", "safari", "webkit 17", "ios"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0", "edge", "chromium 131", "windows"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:133.0) Gecko/20100101 Firefox/133.0", "firefox", "gecko 133", "macos"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/108.0.0.0 Safari/537.36", "chrome", "chromium 108", "windows"},
		{"", "none", "", "other"},
		{"Mozilla/5.0 (Windows NT 10.0) Chrome/" + strings.Repeat("7", 256) + ".0 Safari/537.36", "chrome", "chromium", "windows"},
	} {
		got := ClassifyBrowser(c.ua)
		if got.Family != c.family || got.Engine != c.engine || got.OS != c.os {
			t.Errorf("ClassifyBrowser(%.60q…) = %+v，想要 %s / %s / %s", c.ua, got, c.family, c.engine, c.os)
		}
	}
}

// 用户碰壁记 Info、msg 是 NoticeMessage（不混进前端报错排行），只带代号、页面模板与浏览器。
func TestRecordNotice(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	ctx := plog.With(context.Background(), zap.New(core))
	New().Record(ctx, Report{App: "customer", Source: SourceNotice, Name: "checkout.sub_gone.renew", Message: "x", Page: "#/checkout?renew=42"})
	all := logs.All()
	if len(all) != 1 || all[0].Message != NoticeMessage || all[0].Level != zap.InfoLevel {
		t.Fatalf("应写一条 Info %q，实际 %+v", NoticeMessage, all)
	}
	f := all[0].ContextMap()
	if f["kind"] != "checkout.sub_gone.renew" || f["page"] != "/checkout" || f["app"] != "customer" || f["message"] != nil {
		t.Fatalf("字段不对：%v", f)
	}
}

// 启动哨兵的能力探测原样记下（UA 自报的内核版本不可信，靠它估真实版本）；不是 0/1 串的（浏览器能塞任意文本）不记。
func TestRecordBootProbe(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	ctx := plog.With(context.Background(), zap.New(core))
	for _, p := range []string{"1110000", "11x0000", "alice@example.test", ""} {
		New().Record(ctx, Report{App: "customer", Source: "boot", Name: "SyntaxError", Message: "Unexpected token ?", Probe: p})
	}
	all := logs.All()
	if len(all) != 4 {
		t.Fatalf("应写 4 条，实际 %d", len(all))
	}
	if got := all[0].ContextMap()["probe"]; got != "1110000" {
		t.Fatalf("探测串没记下：%v", got)
	}
	for _, e := range all[1:] {
		if got, ok := e.ContextMap()["probe"]; ok {
			t.Fatalf("不合形状的探测串不该记：%v", got)
		}
	}
}

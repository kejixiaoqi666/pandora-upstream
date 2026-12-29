package service

import (
	"context"
	"testing"
)

func TestClassifyScanUA(t *testing.T) {
	cases := []struct {
		ua      string
		kind    uaKind
		channel string
	}{
		{"Mozilla/5.0 (iPhone) MicroMessenger/8.0.50", uaPreview, "微信"},
		{"Mozilla/5.0 wxwork/4.1 MicroMessenger/7", uaPreview, "企业微信"},
		{"DingTalkBot-LinkService/1.0", uaPreview, "钉钉"},
		{"Mozilla/5.0 Lark/7.1 Feishu", uaPreview, "飞书"},
		{"TelegramBot (like TwitterBot)", uaPreview, "Telegram"},
		{"Mozilla/5.0 (compatible; Bytespider; spider-feedback@bytedance.com)", uaPreview, "字节跳动"},
		{"Mozilla/5.0 (Linux; Android 13) AlipayClient/10.5", uaPreview, "支付宝"},
		{"curl/8.5.0", uaScript, "curl"},
		{"python-requests/2.31.0", uaScript, "python-requests"},
		{"Go-http-client/1.1", uaScript, "go-http-client"},
		{"Mozilla/5.0 HeadlessChrome/120", uaScript, "mozilla"},
		{"", uaScript, "空 UA"},
		// 真客户端：即使带了 okhttp 之类的库名也不算脚本
		{"clash-verge/v2.5.8", uaOther, ""},
		{"ClashMetaForAndroid/2.11.29 okhttp/4.12", uaOther, ""},
		{"Shadowrocket/2070 CFNetwork/1494", uaOther, ""},
		{"sing-box 1.9.0", uaOther, ""},
		// 普通浏览器不报；夸克、UC、QQ 浏览器、百度 App 是浏览器，不是聊天软件的预览（12-29 分销客户在夸克里兑换后打不开导入页）
		{"Mozilla/5.0 (Windows NT 10.0) Chrome/120 Safari/537.36", uaOther, ""},
		{"Mozilla/5.0 (iPad; CPU iPhone OS 27_2_1 like Mac OS X; zh-cn) AppleWebKit/601.1.46 (KHTML, like Gecko) Mobile/24B156 Quark/10.21.3.688 Mobile", uaOther, ""},
		{"Mozilla/5.0 (Linux; U; Android 13; zh-CN; 22081212C Build/TKQ1.220829.002) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/100.0.4896.58 UCBrowser/16.4.5.1300 Mobile Safari/537.36", uaOther, ""},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/94.0.4606.71 Safari/537.36 Core/1.94.202.400 QQBrowser/11.9.5355.400", uaOther, ""},
		{"Mozilla/5.0 (Linux; U; Android 13; zh-cn; V2134A Build/TP1A.220624.014) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/109.0.5414.86 MQQBrowser/14.5 Mobile Safari/537.36", uaOther, ""},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 SP-engine/2.80.0 main%2F1.0 baiduboxapp/13.42.0.11 (Baidu; P2 17.0)", uaOther, ""},
		// 聊天软件的内置浏览器照旧算预览：安卓微信的 UA 里也带 MQQBrowser，QQ 带 QQ/
		{"Mozilla/5.0 (Linux; Android 12; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/101.0.4951.74 Mobile Safari/537.36 MQQBrowser/6.2 TBS/046613 MicroMessenger/8.0.47.2560(0x28002F30) WeChat/arm64 Weixin", uaPreview, "微信"},
		{"Mozilla/5.0 (Linux; Android 13; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/109 Mobile Safari/537.36 MQQBrowser/6.2 TBS/046805 V1_AND_SQ_8.9.80 QQ/8.9.80.12440", uaPreview, "QQ"},
	}
	for _, c := range cases {
		k, ch := classifyScanUA(c.ua)
		if k != c.kind || (c.channel != "" && ch != c.channel) {
			t.Errorf("%q: 得到 (%d, %q)，要 (%d, %q)", c.ua, k, ch, c.kind, c.channel)
		}
	}
}

// 链接预览与空 UA 带令牌拉订阅直接拒收、只记拦截（2026-11-29 用户定，不发预警）；脚本只记一条观察照常放行；
// 常规客户端、没带令牌、网站范围、私有 DoH（Check）、UA 放行名单都不受影响；监控模式只记不拦。
func TestCheckRejectsLinkPreview(t *testing.T) {
	ctx := context.Background()
	s, _, _, _ := blockReportService(t, true, ModeEnforce)
	cases := []struct {
		ua, token, want string
	}{
		{"TelegramBot (like TwitterBot)", goodToken, DecisionBlock},
		{"DingTalkBot-LinkService/1.0", goodToken, DecisionBlock},
		{"", goodToken, DecisionBlock},
		{"  ", goodToken, DecisionBlock},
		{"curl/8.5.0", goodToken, DecisionPass},
		{"clash-verge/v2.0.0", goodToken, DecisionPass},
		{"TelegramBot (like TwitterBot)", "", DecisionPass},
		// 浏览器打开订阅链接（导入页）：夸克不是链接预览
		{"Mozilla/5.0 (iPad; CPU iPhone OS 27_2_1 like Mac OS X; zh-cn) AppleWebKit/601.1.46 (KHTML, like Gecko) Mobile/24B156 Quark/10.21.3.688 Mobile", goodToken, DecisionPass},
	}
	for _, c := range cases {
		if got, _ := s.CheckPull(ctx, "198.51.100.7", c.ua, c.token); got != c.want {
			t.Fatalf("%q 令牌=%q：得到 %s，想要 %s", c.ua, c.token, got, c.want)
		}
	}
	// 导入页（浏览器打开订阅链接）不按链接预览拒收：聊天软件里点开的人要能看到它；空 UA 照拒
	page, _, _, _ := blockReportService(t, true, ModeEnforce)
	for _, c := range []struct{ ua, want string }{
		{"Mozilla/5.0 (iPhone) MicroMessenger/8.0.50", DecisionPass},
		{"TelegramBot (like TwitterBot)", DecisionPass},
		{"", DecisionBlock},
	} {
		if got, _ := page.CheckImportPage(ctx, "198.51.100.9", c.ua, goodToken); got != c.want {
			t.Fatalf("导入页 %q：得到 %s，想要 %s", c.ua, got, c.want)
		}
	}
	if got, _ := page.CheckPull(ctx, "198.51.100.9", "Mozilla/5.0 (iPhone) MicroMessenger/8.0.50", goodToken); got != DecisionBlock {
		t.Fatalf("订阅正文照旧拦微信: %s", got)
	}
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "TelegramBot (like TwitterBot)", goodToken); got != DecisionPass {
		t.Fatalf("只管订阅范围，网站入口不拦: %s", got)
	}
	allow := newTestService(ModeEnforce, 0, nil, rule(KindUA, ActionAllow, ScopeAll, "telegrambot"))
	if got, _ := allow.CheckPull(ctx, "198.51.100.7", "TelegramBot (like TwitterBot)", goodToken); got != DecisionPass {
		t.Fatalf("UA 放行名单应能豁免: %s", got)
	}
	// 私有 DoH 走 Check：客户端多不带 UA，空 UA、链接预览、脚本都不能拒也不记（11-29 曾误拦 DoH）
	for _, ua := range []string{"", "TelegramBot (like TwitterBot)", "curl/8.5.0"} {
		doh, _, _, _ := blockReportService(t, true, ModeEnforce)
		if got := doh.Check(ctx, ScopeSubscription, "198.51.100.8", ua, goodToken); got != DecisionPass || len(doh.events) != 0 {
			t.Fatalf("DoH %q 应放行且不记事件：得到 %s，事件 %d 条", ua, got, len(doh.events))
		}
	}
	reasons := map[string]string{}
	for len(s.events) > 0 {
		e := <-s.events
		reasons[e.UserAgent] = e.Reason + "/" + e.Verdict
	}
	for ua, want := range map[string]string{"TelegramBot (like TwitterBot)": ReasonLinkPreview + "/" + VerdictBlocked, "": ReasonEmptyUA + "/" + VerdictBlocked, "curl/8.5.0": ReasonScriptUA + "/" + VerdictObserve} {
		if reasons[ua] != want {
			t.Fatalf("%q 应记 %s，得到 %q（全部 %v）", ua, want, reasons[ua], reasons)
		}
	}
	if _, ok := reasons["clash-verge/v2.0.0"]; ok {
		t.Fatalf("常规客户端不该记事件: %v", reasons)
	}
	mon, _, _, _ := blockReportService(t, true, ModeMonitor)
	if got, _ := mon.CheckPull(ctx, "198.51.100.7", "TelegramBot (like TwitterBot)", goodToken); got != DecisionPass {
		t.Fatalf("监控模式只记不拦: %s", got)
	}
}

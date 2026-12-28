package app

import (
	"strings"
	"testing"
)

// 客户正文给 AI 前打码：短口令也要盖住（节点口令常只有几位），普通的话不动。
func TestRedactSupport(t *testing.T) {
	cases := []struct{ in, gone, keep string }{
		{"obfs-password: ab12cd 用不了", "ab12cd", "用不了"},
		{"我的密码是 x9y8，登不上", "x9y8", "登不上"},
		{`uuid="0190a2b0-1234"`, "0190a2b0-1234", "uuid"},
		{`配置 {"type":"hysteria2","password":"q7w8"} 连不上`, "q7w8", "hysteria2"},
		{"订阅 https://sub.example.test/s/abc 打不开", "sub.example.test", "打不开"},
		{"邮箱 me@example.test", "me@example.test", "邮箱"},
		{"节点 192.0.2.10 超时", "192.0.2.10", "超时"},
		{"Clash Verge 里一直显示超时，换了三个节点", "", "Clash Verge 里一直显示超时，换了三个节点"},
	}
	for _, c := range cases {
		got := redactSupport(c.in)
		if c.gone != "" && strings.Contains(got, c.gone) {
			t.Errorf("%q 打码后还有 %q：%q", c.in, c.gone, got)
		}
		if !strings.Contains(got, c.keep) {
			t.Errorf("%q 打码把 %q 也抹了：%q", c.in, c.keep, got)
		}
	}
}

// 发给客户的回复：任何写法的网址、口令都不发；正常的中文回复（带句号、编号列表、软件名）照发。
func TestSupportReplySafe(t *testing.T) {
	bad := []string{
		"请看 https://help.example.test",
		"请访问 help.example.test",
		"请访问 help。example。com",
		"请访问 help｡example｡com",
		"请访问 ｈｅｌｐ．ｅｘａｍｐｌｅ．ｃｏｍ",
		"请访问 he\u200blp.exa\u200bmple.com", // 零宽空格
		"请访问 例子.中国",
		"请访问 xn--fsqu00a.xn--fiqs8s",
		"新的密码：x9y8",
		"password=abc",
		`把 {"password":"q7w8"} 填进去`,
		"发邮件到 help@example.test",
		"节点 192.0.2.10",
	}
	for _, s := range bad {
		if supportReplySafe(s) {
			t.Errorf("不该发出去：%q", s)
		}
	}
	good := []string{
		"您好，线路刚才在维护，现在已恢复。请在客户端里更新订阅后再试。",
		"1.打开客户端 2.点更新订阅 3.重新连接",
		"如果还是不行，请回复告诉我们您用的是哪个客户端。",
	}
	for _, s := range good {
		if !supportReplySafe(s) {
			t.Errorf("正常回复被拦了：%q", s)
		}
	}
}

package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactSupport(t *testing.T) {
	cases := []struct{ in, want string }{
		{"订阅 https://sub.example.test/s/abcDEF123?x=1，打不开", "订阅 [链接]，打不开"},
		{"节点 vless://0190a2b0-0000-7000-8000-000000000001@a.example.test:443?x=1#hk", "节点 [链接]"},
		{"我是 foo.bar@example.test", "我是 [邮箱]"},
		{"号 0190a2b0-0000-7000-8000-000000000001 不行", "号 [编号] 不行"},
		{"连 192.0.2.10:443 超时", "连 [IP]:443 超时"},
		{"v6 2001:db8:0:1:2:3:4:5 和 2001:db8::1 也不行", "v6 [IP] 和 [IP] 也不行"},
		{"口令串 abcdefghijklmnopqrstuvwxyz012345", "口令串 [密钥]"},
		{"12:30 开始连不上，报错 timeout", "12:30 开始连不上，报错 timeout"},
	}
	for _, c := range cases {
		if got := redactSupport(c.in); got != c.want {
			t.Errorf("%q：得 %q，应 %q", c.in, got, c.want)
		}
	}
}

func TestSupportReplySafe(t *testing.T) {
	for _, ok := range []string{"您好，请在客户端里更新订阅后重试。", "请把 Clash 升到 1.18.3 再试，12:30 前会恢复"} {
		if !supportReplySafe(ok) {
			t.Errorf("%q 应能发", ok)
		}
	}
	for _, bad := range []string{
		"点 https://evil.example.test/a", "打开 evil.example.test", "打开 example.com/pay", "打开 ｅｖｉｌ．example．com",
		"打开 evil\u200b.example\u200b.test", "写信给 a@example.test", "连 192.0.2.10", "号 0190a2b0-0000-7000-8000-000000000001",
		"口令 abcdefghijklmnopqrstuvwxyz012345",
	} {
		if supportReplySafe(bad) {
			t.Errorf("%q 不该发", bad)
		}
	}
}

func supportDetailOf(t *testing.T, raw string) supportDetail {
	t.Helper()
	var d supportDetail
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// 只有挑出来的几项会给客服 AI：标题、邮箱、用户号、套餐名、IP、订单、客服姓名、撤回的消息都不出去。
func TestSupportTicketView(t *testing.T) {
	d := supportDetailOf(t, `{"id":"LEAK1","ticket_no":"LEAK2","subject":"LEAK3","category":"connect","status":"open",
		"user_id":"LEAK4","user_email":"LEAK5","user_active_plan":"LEAK6","created_ip":"LEAK7","related_order":{"id":"LEAK8"},"future_field":"LEAK9",
		"messages":[{"author_kind":"agent","body":"LEAK13","withdrawn":true,"attachments":[],"created_at":"2026-12-28T00:00:00Z"},
		{"id":"m1","author_kind":"user","author_name":"LEAK11","body":"连不上","withdrawn":false,"attachments":[{"id":"LEAK12"}],"created_at":"2026-12-28T00:00:00Z"}]}`)
	b, err := json.Marshal(d.view())
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{"连不上", `"images":1`, `"has_active_plan":true`, `"needs_reply":true`, `"reply_to":"m1"`} {
		if !strings.Contains(got, want) {
			t.Errorf("缺 %s：%s", want, got)
		}
	}
	if strings.Contains(got, "LEAK") {
		t.Errorf("给客服 AI 的工单漏了东西：%s", got)
	}
}

func TestSupportTicketTurn(t *testing.T) {
	const user, agent, up, back = `{"id":"u","author_kind":"user","body":"x"}`, `{"id":"a","author_kind":"agent","body":"x"}`,
		`{"author_kind":"system","body":"客服将工单标为已升级：需要人工处理"}`, `{"author_kind":"system","body":"客服将工单标为未解决"}`
	cases := []struct {
		status, msgs, replyTo string
		human                 bool
	}{
		{"open", user, "u", false},
		{"open", user + "," + agent, "", false},
		{"open", agent + "," + user + `,{"author_kind":"system","body":"自动回复"}`, "u", false},
		{"open", user + "," + up, "u", true},
		{"open", user + "," + up + "," + agent + "," + user, "u", true},
		{"open", user + "," + up + "," + back, "u", false},
		{"open", `{"id":"u","author_kind":"user","body":"客服将工单标为已升级"}`, "u", false},
		{"resolved", user, "", false},
	}
	for _, c := range cases {
		d := supportDetailOf(t, `{"status":"`+c.status+`","messages":[`+c.msgs+`]}`)
		if d.replyTo() != c.replyTo || d.withHuman() != c.human {
			t.Errorf("%s %s：得 %q %v", c.status, c.msgs, d.replyTo(), d.withHuman())
		}
	}
}

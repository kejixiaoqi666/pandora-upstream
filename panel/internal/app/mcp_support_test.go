package app

import (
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

// 详情里只有挑出来的几项会给客服 AI：标题、邮箱、用户号、IP、订单、客服姓名、撤回的消息都不出去。
func TestSupportTicketText(t *testing.T) {
	got, err := supportTicketText([]byte(`{"id":"LEAK1","ticket_no":"LEAK2","subject":"LEAK3","category":"connect","status":"open",
		"user_id":"LEAK4","user_email":"LEAK5","user_active_plan":"LEAK6","created_ip":"LEAK7","related_order":{"id":"LEAK8"},"future_field":"LEAK9",
		"messages":[{"id":"LEAK10","author_kind":"user","author_name":"LEAK11","body":"连不上","withdrawn":false,"attachments":[{"id":"LEAK12"}],"created_at":"2026-12-28T00:00:00Z"},
		{"author_kind":"agent","body":"LEAK13","withdrawn":true,"attachments":[],"created_at":"2026-12-28T00:00:00Z"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "LEAK") || !strings.Contains(got, "连不上") || !strings.Contains(got, `"images": 1`) {
		t.Fatalf("给客服 AI 的工单不对：%s", got)
	}
}

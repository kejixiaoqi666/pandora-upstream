package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// supportCall 调客服工具，回是否出错与整段文字（客服工具不套后台的状态码外壳）。
func supportCall(t *testing.T, sess *mcp.ClientSession, tool string, args map[string]any) (bool, string) {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("调 %s：%v", tool, err)
	}
	return res.IsError, res.Content[0].(*mcp.TextContent).Text
}

// 客服令牌经真 MCP 客户端走真后台引擎：只有四个工单工具；读到的工单不带邮箱、密钥与链接；回复带链接（含中文句号写法）的不发；
// 回过的、客户又发了的、转了人工的都不能再回；别的管理员的令牌拿旧的 reply_to 抢着回或转人工，工单服务在锁里回 409。
func TestMCPSupportTokenEndToEnd(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	_, admin := s.admin()
	srv := httptest.NewServer(s.adm)
	t.Cleanup(srv.Close)
	if err := s.svc.settings.SetSwitch(ctx, settingssvc.SwitchReleaseAdminMCP, true, ""); err != nil {
		t.Fatal(err)
	}

	tok := s.createToken(admin, "support")
	if !strings.HasPrefix(tok, "pdsup_") {
		t.Fatalf("客服令牌前缀不对：%q", tok[:6])
	}
	// 换成运维前缀就不认：哈希连前缀一起算（旧程序只认 pdmcp_，回滚后也拿它当不了只读令牌）
	if code, _ := s.do(s.adm, http.MethodPost, "/v1/mcp", `{}`, map[string]string{"Authorization": "Bearer pdmcp_" + tok[len("pdsup_"):]}); code != http.StatusUnauthorized {
		t.Fatalf("换了前缀的客服令牌应 401，得 %d", code)
	}
	sess := mcpSession(t, srv.URL, tok)
	tools, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	if slices.Sort(names); !slices.Equal(names, []string{"escalate_ticket", "list_tickets", "read_ticket", "reply_ticket"}) {
		t.Fatalf("客服令牌的工具 %v", names)
	}

	// 客户建单：正文里有邮箱、短口令（Clash 的 obfs-password 只有 6 位）和订阅链接
	_, user := s.user()
	code, body := s.api(s.pub, user, http.MethodPost, "/v1/support/tickets",
		`{"category":"connect","body":"连不上，订阅 https://sub.example.test/s/abc 发给 me@example.test，obfs-password: ab12cd"}`)
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("用户建工单 %d %s", code, body)
	}
	id := decode[struct {
		ID string `json:"id"`
	}](t, body).ID

	if isErr, text := supportCall(t, sess, "list_tickets", map[string]any{}); isErr || !strings.Contains(text, id) {
		t.Fatalf("待回复列表应有新工单：%s", text)
	}
	read := func() (string, string) {
		t.Helper()
		isErr, text := supportCall(t, sess, "read_ticket", map[string]any{"id": id})
		if isErr {
			t.Fatalf("读工单：%s", text)
		}
		return decode[struct {
			ReplyTo string `json:"reply_to"`
		}](t, text).ReplyTo, text
	}
	replyTo, text := read()
	for _, leak := range []string{"me@example.test", "ab12cd", "sub.example.test", "user_email", "user_id"} {
		if strings.Contains(text, leak) {
			t.Fatalf("读到的工单带出了 %q：%s", leak, text)
		}
	}
	if replyTo == "" || !strings.Contains(text, `"needs_reply": true`) {
		t.Fatalf("新工单应等着回复：%s", text)
	}
	agentMsgs := func() int64 {
		return s.count(`SELECT count(*) FROM ticket_messages WHERE ticket_id = ? AND author_kind = 'agent'`, id)
	}

	// 回复里藏网址（中文句号、全角）、口令的不发
	for _, bad := range []string{"请访问 help。example。com 看教程", "请访问 ｈｅｌｐ．ｅｘａｍｐｌｅ．ｃｏｍ", "新的密码：x9y8"} {
		if isErr, text := supportCall(t, sess, "reply_ticket", map[string]any{"id": id, "reply_to": replyTo, "body": bad}); !isErr || !strings.Contains(text, "没有发送") {
			t.Fatalf("%q 不该发出去：%s", bad, text)
		}
	}
	if isErr, _ := supportCall(t, sess, "reply_ticket", map[string]any{"id": id, "reply_to": "0190a2b0-0000-7000-8000-000000000000", "body": "您好"}); !isErr {
		t.Fatal("对不上的 reply_to 不该发出去")
	}
	if n := agentMsgs(); n != 0 {
		t.Fatalf("被拒的回复落了 %d 条", n)
	}
	if isErr, text := supportCall(t, sess, "reply_ticket", map[string]any{"id": id, "reply_to": replyTo, "body": "您好，线路刚恢复，请更新订阅后再试。"}); isErr {
		t.Fatalf("正常回复：%s", text)
	}
	if n := agentMsgs(); n != 1 {
		t.Fatalf("回复应落一条客服消息，得 %d", n)
	}
	// 同一条客户消息再回：MCP 先拦；另一个管理员的令牌拿旧的 reply_to 直接调接口，工单服务在锁里 409
	if isErr, _ := supportCall(t, sess, "reply_ticket", map[string]any{"id": id, "reply_to": replyTo, "body": "再说一遍"}); !isErr {
		t.Fatal("回过的消息不该再回")
	}
	if code, body := s.api(s.adm, admin, http.MethodPost, "/v1/tickets/"+id+"/reply", `{"body":"抢着回","expect_reply_to":"`+replyTo+`"}`); code != http.StatusConflict {
		t.Fatalf("旧 reply_to 抢着回应 409：%d %s", code, body)
	}
	if code, body := s.api(s.adm, admin, http.MethodPost, "/v1/tickets/"+id+"/status", `{"status":"escalated","reason":"x","expect_reply_to":"`+replyTo+`"}`); code != http.StatusConflict {
		t.Fatalf("旧 reply_to 转人工应 409：%d %s", code, body)
	}
	if n := agentMsgs(); n != 1 {
		t.Fatalf("抢着回不该落消息，得 %d 条", n)
	}

	// 客户追问，人工在后台接手（升级）：AI 不能再回，列表里也没有了
	if code, body := s.api(s.pub, user, http.MethodPost, "/v1/support/tickets/"+id+"/reply", `{"body":"还是不行"}`); code != http.StatusOK {
		t.Fatalf("用户追问 %d %s", code, body)
	}
	replyTo2, _ := read()
	if replyTo2 == "" || replyTo2 == replyTo {
		t.Fatalf("追问后应换成新的 reply_to：%q", replyTo2)
	}
	if code, body := s.api(s.adm, admin, http.MethodPost, "/v1/tickets/"+id+"/status", `{"status":"escalated","reason":"我来处理"}`); code != http.StatusOK {
		t.Fatalf("人工接手 %d %s", code, body)
	}
	if _, text := read(); !strings.Contains(text, `"with_human": true`) || strings.Contains(text, `"reply_to"`) {
		t.Fatalf("人工接手后应 with_human、没有 reply_to：%s", text)
	}
	if isErr, text := supportCall(t, sess, "reply_ticket", map[string]any{"id": id, "reply_to": replyTo2, "body": "我来答"}); !isErr || !strings.Contains(text, "已转人工") {
		t.Fatalf("转了人工的不该再回：%s", text)
	}
	if code, body := s.api(s.adm, admin, http.MethodPost, "/v1/tickets/"+id+"/reply", `{"body":"抢着回","expect_reply_to":"`+replyTo2+`"}`); code != http.StatusConflict {
		t.Fatalf("转了人工后带 reply_to 回复应 409：%d %s", code, body)
	}
	if _, text := supportCall(t, sess, "list_tickets", map[string]any{}); strings.Contains(text, id) {
		t.Fatalf("转了人工的不该再列出来：%s", text)
	}
	// 人工改回未解决：AI 重新接手
	if code, body := s.api(s.adm, admin, http.MethodPost, "/v1/tickets/"+id+"/status", `{"status":"open"}`); code != http.StatusOK {
		t.Fatalf("改回未解决 %d %s", code, body)
	}
	if r, text := read(); r != replyTo2 {
		t.Fatalf("改回未解决后应等着回客户的追问：%s", text)
	}
	if isErr, text := supportCall(t, sess, "escalate_ticket", map[string]any{"id": id, "reply_to": replyTo2}); isErr {
		t.Fatalf("转人工：%s", text)
	}
	if _, text := read(); !strings.Contains(text, `"with_human": true`) {
		t.Fatalf("转人工后应 with_human：%s", text)
	}
}

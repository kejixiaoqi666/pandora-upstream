package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	authsvc "github.com/aegispanel/aegis/internal/module/auth/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// bearerHost 给每个请求带上令牌，并把 Host 改成面板域名：后台在 nginx 后面时 Host 恒为域名、来源是回环，
// 这正是 SDK 缺省的本机防护会拒的形状。
type bearerHost struct{ token string }

func (b bearerHost) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	r.Host = "panel.example.test"
	return http.DefaultTransport.RoundTrip(r)
}

func mcpSession(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "pg-test", Version: "1"}, nil)
	sess, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   url + "/v1/mcp",
		HTTPClient: &http.Client{Transport: bearerHost{token}},
	}, nil)
	if err != nil {
		t.Fatalf("连 MCP：%v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

// mcpCall 调一个工具，回内层请求的状态码与整段文字。
func mcpCall(t *testing.T, sess *mcp.ClientSession, tool string, args map[string]any) (int, string) {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("调 %s：%v", tool, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var out struct {
		Status int `json:"status"`
	}
	_ = json.Unmarshal([]byte(text), &out)
	return out.Status, text
}

func (s *stack) createToken(admin, scope string) string {
	s.t.Helper()
	code, body := s.api(s.adm, admin, http.MethodPost, "/v1/api-tokens", `{"name":"pg `+scope+`","scope":"`+scope+`","days":30}`)
	if code != http.StatusCreated {
		s.t.Fatalf("建令牌 %d %s", code, body)
	}
	return decode[struct {
		Secret string `json:"secret"`
	}](s.t, body).Secret
}

// AI 运维令牌经真 MCP 客户端走真后台引擎：开关、两种范围、一律拒绝的接口、密钥字段、审计记成 api_token、
// 令牌不能直接当会话用、吊销与改密（纪元）当场失效且记进库。
func TestMCPAdminTokensEndToEnd(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	adminID, admin := s.admin()
	srv := httptest.NewServer(s.adm)
	t.Cleanup(srv.Close)

	// 发布开关种成关：令牌接口与 MCP 入口都 503
	if code, body := s.api(s.adm, admin, http.MethodGet, "/v1/api-tokens", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("开关关着列令牌应 503：%d %s", code, body)
	}
	if code, _ := s.do(s.adm, http.MethodPost, "/v1/mcp", `{}`, map[string]string{"Authorization": "Bearer " + "pdmcp_x"}); code != http.StatusServiceUnavailable {
		t.Fatalf("开关关着 MCP 入口应 503：%d", code)
	}
	if err := s.svc.settings.SetSwitch(ctx, settingssvc.SwitchReleaseAdminMCP, true, ""); err != nil {
		t.Fatal(err)
	}

	read := s.createToken(admin, "read")
	write := s.createToken(admin, "write")
	if !strings.HasPrefix(read, "pdmcp_") || read == write {
		t.Fatalf("令牌明文不对：%q %q", read, write)
	}

	// 令牌不是会话：直接拿它调后台接口一律 401
	if code, _ := s.api(s.adm, read, http.MethodGet, "/v1/switches", ""); code != http.StatusUnauthorized {
		t.Fatalf("令牌直接调接口应 401，得 %d", code)
	}
	// 没带令牌、乱写的令牌：MCP 入口 401
	for _, tok := range []string{"", "pdmcp_" + strings.Repeat("A", 43)} {
		if code, _ := s.do(s.adm, http.MethodPost, "/v1/mcp", `{}`, map[string]string{"Authorization": "Bearer " + tok}); code != http.StatusUnauthorized {
			t.Fatalf("令牌 %q 应 401，得 %d", tok, code)
		}
	}

	// 只读令牌：没有 admin_request；能读；一律拒绝的接口与改动被拦
	rs := mcpSession(t, srv.URL, read)
	tools, err := rs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	if slices.Sort(names); !slices.Equal(names, []string{"admin_get", "list_endpoints"}) {
		t.Fatalf("只读令牌的工具 %v", names)
	}
	if code, text := mcpCall(t, rs, "admin_get", map[string]any{"path": "/switches"}); code != 200 || !strings.Contains(text, "release.admin.mcp") {
		t.Fatalf("只读令牌读开关：%d %s", code, text)
	}
	for _, p := range []string{"/me", "/api-tokens", "/v1/api-tokens"} {
		if code, text := mcpCall(t, rs, "admin_get", map[string]any{"path": p}); code != 403 {
			t.Fatalf("%s 应 403：%d %s", p, code, text)
		}
	}
	_, list := mcpCall(t, rs, "list_endpoints", map[string]any{})
	if !strings.Contains(list, "GET /switches") || strings.Contains(list, "POST /switches/:code") || strings.Contains(list, "/auth/") || strings.Contains(list, "/api-tokens") {
		t.Fatalf("只读令牌的接口表不对：%s", list)
	}

	// 可写令牌：改开关成功，审计记成这个管理员、认证方式 api_token
	ws := mcpSession(t, srv.URL, write)
	before := s.count(`SELECT count(*) FROM audit_events WHERE actor_id = ? AND auth_context = 'api_token'`, adminID)
	if code, text := mcpCall(t, ws, "admin_request", map[string]any{
		"method": "POST", "path": "/switches/behavior.tracking", "body": map[string]any{"enabled": true, "reason": ""},
	}); code != 200 {
		t.Fatalf("可写令牌拨开关：%d %s", code, text)
	}
	if after := s.count(`SELECT count(*) FROM audit_events WHERE actor_id = ? AND auth_context = 'api_token' AND actor_kind = 'admin'`, adminID); after != before+1 {
		t.Fatalf("改动应留一条 api_token 审计：%d → %d", before, after)
	}
	// 令牌不能建令牌；正文带密钥字段的拒；签发密钥的接口拒
	for _, c := range []map[string]any{
		{"method": "POST", "path": "/api-tokens", "body": map[string]any{"name": "x", "scope": "write", "days": 90}},
		{"method": "POST", "path": "/settings/mail", "body": map[string]any{"smtp": map[string]any{"password": "hunter2"}}},
		{"method": "POST", "path": "/doh-keys", "body": map[string]any{"label": "x"}},
		// 不填密钥时服务端生成，响应里就是明文签名密钥
		{"method": "POST", "path": "/plugin-hooks", "body": map[string]any{"code": "pg-hook", "url": "https://hooks.example.test/x", "events": []string{"order.paid"}}},
	} {
		if code, text := mcpCall(t, ws, "admin_request", c); code != 403 {
			t.Fatalf("%v 应 403：%d %s", c["path"], code, text)
		}
	}
	// 吊销：当场失效
	var readID uuid.UUID
	s.scan(`SELECT id FROM admin_api_tokens WHERE user_id = ? AND scope = 'read'`, []any{adminID}, &readID)
	if code, body := s.api(s.adm, admin, http.MethodDelete, "/v1/api-tokens/"+readID.String(), ""); code != http.StatusNoContent {
		t.Fatalf("吊销 %d %s", code, body)
	}
	if code, _ := s.do(s.adm, http.MethodPost, "/v1/mcp", `{}`, map[string]string{"Authorization": "Bearer " + read}); code != http.StatusUnauthorized {
		t.Fatalf("吊销后应 401，得 %d", code)
	}
	// 改密、停用这类推进凭据纪元的事之后，旧令牌一律不认，而且在库里记成吊销：
	// Redis 的纪元丢了、计数又回到签发时的值，令牌也不复活
	stale, err := s.svc.auth.Authenticate(ctx, authn.AudienceAdmin, admin)
	if err != nil {
		t.Fatal(err)
	}
	var writeEpoch string
	s.scan(`SELECT epoch FROM admin_api_tokens WHERE user_id = ? AND scope = 'write'`, []any{adminID}, &writeEpoch)
	if err := s.svc.auth.RevokeUser(ctx, adminID, ""); err != nil {
		t.Fatal(err)
	}
	if code, _ := s.do(s.adm, http.MethodPost, "/v1/mcp", `{}`, map[string]string{"Authorization": "Bearer " + write}); code != http.StatusUnauthorized {
		t.Fatalf("纪元推进后应 401，得 %d", code)
	}
	if n := s.count(`SELECT count(*) FROM admin_api_tokens WHERE user_id = ? AND revoked_at IS NULL`, adminID); n != 0 {
		t.Fatalf("改密后库里还有 %d 个没吊销的令牌", n)
	}
	if err := s.mr.Set("uepoch:"+adminID.String(), writeEpoch); err != nil {
		t.Fatal(err)
	}
	if code, _ := s.do(s.adm, http.MethodPost, "/v1/mcp", `{}`, map[string]string{"Authorization": "Bearer " + write}); code != http.StatusUnauthorized {
		t.Fatalf("纪元回到签发时的值后应仍 401，得 %d", code)
	}
	// 鉴权通过之后才改了密的旧会话：签不出令牌
	if _, _, err := s.svc.auth.CreateAPIToken(authn.With(ctx, stale), authsvc.CreateAPITokenInput{Name: "pg late", Scope: authn.ScopeRead, Days: 1}); errs.As(err).Code != errs.Unauthorized {
		t.Fatalf("会话已吊销还签出令牌：%v", err)
	}
	if n := s.count(`SELECT count(*) FROM admin_api_tokens WHERE name = 'pg late'`); n != 0 {
		t.Fatalf("旧会话签出了 %d 个令牌", n)
	}
}

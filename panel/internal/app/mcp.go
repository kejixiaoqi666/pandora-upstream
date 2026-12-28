package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"

	authh "github.com/aegispanel/aegis/internal/module/auth/handler"
	authsvc "github.com/aegispanel/aegis/internal/module/auth/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/zap"
)

// AI 运维（MCP）入口：POST /v1/mcp 挂在后台引擎上，AI 客户端带 AI 运维令牌（Authorization: Bearer pdmcp_…）用 MCP 的
// Streamable HTTP（无会话、回 JSON）调三个工具：列接口、读、改。读和改都在进程里转给后台引擎本身，
// 所以校验、审计（认证方式记 api_token）、只读模式、幂等、限额与浏览器里点的完全一样；能调什么由 auth 的 APITokenGate 定。
// 客服令牌（pdsup_…）另走一套只管工单的四个工具，见 mcp_support.go。入口本身挂发布开关 release.admin.mcp（关着回 503）。

const (
	// mcpBodyMax 是转回给 AI 的响应正文上限；后台列表一页通常几十 KB，超了截断并说明。
	mcpBodyMax = 256 << 10
	mcpPath    = "/v1/mcp"
)

// mcpAuth 是 MCP 入口对 auth service 的要求。
type mcpAuth interface {
	AuthenticateAPIToken(ctx context.Context, plain string) (uuid.UUID, authn.Principal, error)
}

// mcpEndpoint 是 MCP 入口。eng 是后台引擎（工具调用转给它），routes 是挂完路由后取的后台接口表。
type mcpEndpoint struct {
	auth   mcpAuth
	eng    http.Handler
	routes []gin.RouteInfo
	log    *zap.Logger
	sdk    http.Handler
}

type mcpCaller struct {
	principal authn.Principal
	tokenID   uuid.UUID
	meta      reqmeta.Meta
}

type mcpCallerKey struct{}

// mountMCP 在后台引擎上挂 POST /v1/mcp；要在别的路由都挂完之后调（列接口用的是这一刻的路由表）。
func mountMCP(eng *gin.Engine, auth mcpAuth, release gin.HandlerFunc, log *zap.Logger) {
	m := &mcpEndpoint{auth: auth, eng: eng, log: log}
	for _, ri := range eng.Routes() {
		if strings.HasPrefix(ri.Path, "/v1/") {
			m.routes = append(m.routes, ri)
		}
	}
	sort.Slice(m.routes, func(i, j int) bool {
		if m.routes[i].Path != m.routes[j].Path {
			return m.routes[i].Path < m.routes[j].Path
		}
		return m.routes[i].Method < m.routes[j].Method
	})
	m.sdk = mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		caller, ok := r.Context().Value(mcpCallerKey{}).(mcpCaller)
		if !ok {
			return nil // 不会发生：入口校验过令牌才交给 SDK
		}
		return m.server(caller)
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// SDK 缺省拒绝「从回环地址进来、Host 却不是 localhost」的请求（防 DNS 重绑定打本机上没鉴权的 MCP 服务）。
		// 后台监听本来就只绑回环、前面是 nginx，Host 恒为面板域名，不关它就全是 403；这里每个请求都要带令牌，重绑定拿不到令牌。
		DisableLocalhostProtection: true,
	})
	eng.POST(mcpPath, release, m.serve)
}

// serve 校验令牌，把调用方放进请求再交给 SDK。
func (m *mcpEndpoint) serve(c *gin.Context) {
	raw := ""
	if h := c.GetHeader("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		raw = strings.TrimSpace(h[7:])
	}
	if !authsvc.IsAPIToken(raw) {
		c.Header("WWW-Authenticate", `Bearer realm="pandora-mcp"`)
		httpx.Fail(c, errs.Newf(errs.Unauthorized, "需要 AI 运维令牌：在后台「设置 › AI 运维」建一个"))
		return
	}
	ctx := c.Request.Context()
	tokenID, p, err := m.auth.AuthenticateAPIToken(ctx, raw)
	if err != nil {
		if errs.As(err).Code == errs.Unauthorized {
			c.Header("WWW-Authenticate", `Bearer realm="pandora-mcp", error="invalid_token"`)
		}
		httpx.Fail(c, err)
		return
	}
	caller := mcpCaller{principal: p, tokenID: tokenID, meta: reqmeta.From(ctx)}
	m.sdk.ServeHTTP(c.Writer, c.Request.WithContext(context.WithValue(ctx, mcpCallerKey{}, caller)))
}

const mcpInstructions = `这是 Pandora 机场面板的管理后台（管理员权限）。三个工具：list_endpoints 列出能调的后台接口，
admin_get 读，admin_request 改（只有可写令牌有）。路径不带 /v1，如 /servers、/users?q=邮箱 写成 path="/users"、query="q=邮箱"。
约定：金额是整数「分」；流量是字节；时间是带时区的 ISO 8601（站点时区缺省北京时间）；请求体里多余的字段会被 422 拒绝，
422 的 fields 写着哪个字段不对。PUT 是整张表单覆盖：先 admin_get 读现状，原样带上全部字段，只换要改的几项，
带 row_version 或 expected_row_version 的照读到的值带回去（别人刚改过会回 409，重新读）。
运维常用：/dashboard 开头的是总览与统计，/servers 与 /nodes 是服务器与节点（在线状态、流量、版本），/users、/orders、
/subscriptions 是用户、订单与订阅，/tickets 是工单，/guard 与 /risk 是防御与风控，/system 是系统状态，/audit 是审计日志。
改动前先跟用户确认；登录、口令、两步验证、签发密钥和明文卡密的接口不对令牌开放，要请管理员在后台自己做。`

type listEndpointsInput struct {
	Filter string `json:"filter,omitempty" jsonschema:"只列路径里含这段文字的接口，如 servers、users；留空列全部"`
}

type adminGetInput struct {
	Path  string `json:"path" jsonschema:"后台接口路径，不带 /v1 与查询串，如 /servers 或 /users/0190a2b0-…"`
	Query string `json:"query,omitempty" jsonschema:"查询串，不带问号，如 limit=20&offset=0&q=abc"`
}

type adminRequestInput struct {
	Method         string `json:"method" jsonschema:"POST、PUT、PATCH 或 DELETE"`
	Path           string `json:"path" jsonschema:"后台接口路径，不带 /v1 与查询串"`
	Query          string `json:"query,omitempty" jsonschema:"查询串，不带问号；一般不用"`
	Body           any    `json:"body,omitempty" jsonschema:"JSON 请求体；没有请求体的接口不填"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"幂等键：同一个改动重试时带同一个值，换了改动就换新值；不填自动生成一个"`
}

// server 按调用方建一个 MCP 服务：只读令牌不给 admin_request；客服令牌是另一套只管工单的工具（mcp_support.go）。
func (m *mcpEndpoint) server(caller mcpCaller) *mcp.Server {
	if caller.principal.TokenScope == authn.ScopeSupport {
		return m.supportServer(caller)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "pandora-admin", Title: "Pandora 后台", Version: "1"},
		&mcp.ServerOptions{Instructions: mcpInstructions})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_endpoints",
		Description: "列出这个令牌能调的后台接口（方法与路径模板，:id 这类是要换成真实值的参数）。不确定有什么接口时先调它。",
		Annotations: &mcp.ToolAnnotations{Title: "列出后台接口", ReadOnlyHint: true},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in listEndpointsInput) (*mcp.CallToolResult, any, error) {
		return textResult(m.endpoints(caller.principal.TokenScope, in.Filter), false), nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "admin_get",
		Description: "GET 一个后台接口，回状态码与 JSON 正文。列表接口一般收 limit、offset 与 q。",
		Annotations: &mcp.ToolAnnotations{Title: "读后台数据", ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in adminGetInput) (*mcp.CallToolResult, any, error) {
		return m.call(ctx, caller, http.MethodGet, in.Path, in.Query, nil, ""), nil, nil
	})
	if caller.principal.TokenScope == authn.ScopeWrite {
		destructive := true
		mcp.AddTool(s, &mcp.Tool{
			Name: "admin_request",
			Description: "对后台接口发 POST、PUT、PATCH 或 DELETE，和管理员在后台点按钮一样立即生效、写审计。" +
				"PUT 是整张表单：先 admin_get 读现状、原样带上全部字段只改要改的。动钱、删数据、动用户之前先和用户确认。",
			Annotations: &mcp.ToolAnnotations{Title: "改后台数据", DestructiveHint: &destructive},
		}, func(ctx context.Context, _ *mcp.CallToolRequest, in adminRequestInput) (*mcp.CallToolResult, any, error) {
			method := strings.ToUpper(strings.TrimSpace(in.Method))
			switch method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			default:
				return textResult("method 只能是 POST、PUT、PATCH 或 DELETE；读数据用 admin_get", true), nil, nil
			}
			var body []byte
			if in.Body != nil {
				b, err := json.Marshal(in.Body)
				if err != nil {
					return textResult("body 不是合法的 JSON", true), nil, nil
				}
				body = b
			}
			key := strings.TrimSpace(in.IdempotencyKey)
			if key == "" {
				key = "mcp-" + uuid.NewString()
			}
			return m.call(ctx, caller, method, in.Path, in.Query, body, key), nil, nil
		})
	}
	return s
}

// endpoints 列出令牌能调的接口，一行一个「方法 路径」。
func (m *mcpEndpoint) endpoints(scope, filter string) string {
	filter = strings.ToLower(strings.TrimSpace(filter))
	var b strings.Builder
	n := 0
	for _, ri := range m.routes {
		route := strings.TrimPrefix(ri.Path, "/v1")
		if ri.Method == http.MethodHead || authh.APITokenRouteRefused(ri.Method, route) {
			continue
		}
		if !authh.APITokenScopeAllows(scope, ri.Method, route) {
			continue
		}
		if filter != "" && !strings.Contains(strings.ToLower(route), filter) {
			continue
		}
		fmt.Fprintf(&b, "%s %s\n", ri.Method, route)
		n++
	}
	if n == 0 {
		return "没有匹配的接口"
	}
	return b.String()
}

// call 把一次工具调用转成后台引擎上的请求：主体是令牌的，来源 IP 与 UA 取 MCP 请求的（审计照常记来源）。
func (m *mcpEndpoint) call(ctx context.Context, caller mcpCaller, method, path, query string, body []byte, idemKey string) *mcp.CallToolResult {
	path = strings.TrimSpace(path)
	if p, ok := strings.CutPrefix(path, "/v1/"); ok {
		path = "/" + p
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") || strings.Contains(path, "..") {
		return textResult("path 要以 / 开头，不带 /v1、查询串与 ..，如 /servers；查询串放 query", true)
	}
	query = strings.TrimPrefix(strings.TrimSpace(query), "?")
	if _, err := url.ParseQuery(query); err != nil {
		return textResult("query 不是合法的查询串，如 limit=20&q=abc", true)
	}
	target := "/v1" + path
	if query != "" {
		target += "?" + query
	}
	rec, err := m.forward(ctx, caller, method, target, body, idemKey)
	if err != nil {
		return textResult("path 不合法："+err.Error(), true)
	}

	out := map[string]any{"status": rec.status, "request_id": rec.Header().Get("X-Request-ID")}
	ctype := rec.Header().Get("Content-Type")
	isJSON := strings.HasPrefix(ctype, "application/json")
	switch {
	case rec.buf.Len() == 0:
	case isJSON && rec.truncated:
		out["note"] = fmt.Sprintf("正文超过 %d KB，只给前面一段（不是完整 JSON）；用 limit 或筛选条件取小一点的一页", mcpBodyMax>>10)
		out["body_text"] = rec.buf.String()
	case isJSON && json.Valid(rec.buf.Bytes()):
		out["body"] = json.RawMessage(rec.buf.Bytes())
	default:
		// CSV 导出这类：不转给 AI，只说是什么、多大
		out["note"] = fmt.Sprintf("响应不是 JSON（%s，%d 字节），不转给 AI；要文件请在后台下载", ctype, rec.buf.Len())
	}
	text, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return textResult("整理响应失败", true)
	}
	return textResult(string(text), rec.status >= 400)
}

// forward 以令牌的身份在后台引擎上走一次请求（target 带 /v1 与查询串）：主体是令牌的，来源 IP 与 UA 取 MCP 请求的。
func (m *mcpEndpoint) forward(ctx context.Context, caller mcpCaller, method, target string, body []byte, idemKey string) (*cappedRecorder, error) {
	req, err := http.NewRequestWithContext(authn.With(ctx, caller.principal), method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	if caller.meta.IP != "" {
		req.Header.Set("X-Real-IP", caller.meta.IP)
	}
	req.Header.Set("User-Agent", strings.TrimSpace("pandora-mcp "+caller.meta.UserAgent))
	req.RemoteAddr = "127.0.0.1:0"

	rec := newCappedRecorder(mcpBodyMax)
	m.eng.ServeHTTP(rec, req)
	m.log.Info("AI 运维令牌调用后台接口",
		zap.String("token_id", caller.tokenID.String()), zap.String("method", method), zap.Int("status", rec.status),
		zap.String("inner_request_id", rec.Header().Get("X-Request-ID")))
	return rec, nil
}

func textResult(text string, isErr bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isErr}
}

// cappedRecorder 收下后台引擎的响应，正文只留前 max 字节。
type cappedRecorder struct {
	header    http.Header
	status    int
	buf       bytes.Buffer
	max       int
	truncated bool
}

func newCappedRecorder(max int) *cappedRecorder {
	return &cappedRecorder{header: http.Header{}, max: max}
}

func (r *cappedRecorder) Header() http.Header { return r.header }

func (r *cappedRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

func (r *cappedRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if room := r.max - r.buf.Len(); room < len(p) {
		r.truncated = true
		if room > 0 {
			r.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return r.buf.Write(p)
}

// mcpSDKEnv 是 MCP SDK 自己读、绕过 PANDORA_ 配置层的环境变量（deps-upgrade skill 第 4 节）：
// MCPGODEBUG 在进程启动时（包初始化）解析，格式不对整个程序直接 panic，格式对时会改 SDK 的兼容行为。
var mcpSDKEnv = []string{"MCPGODEBUG"}

// warnMCPEnv 对已设置的登记变量各告警一次，只记变量名。
func warnMCPEnv(l *zap.Logger) {
	for _, name := range mcpSDKEnv {
		if _, ok := os.LookupEnv(name); ok {
			l.Warn("MCP SDK 会读这个环境变量，它不经 PANDORA_ 配置；格式不对时程序启动即退出", zap.String("env", name))
		}
	}
}

package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// AI 运维令牌（MCP）能调什么，全在这一个文件里：后台引擎上的 APITokenGate 按匹配到的路由模板判，
// 令牌发起的请求（主体带 TokenScope）先过这里，登录会话的请求不受影响。
//
// 一律拒绝的照 prod-admin skill 的 routes.json「refuse」那一类（守卫 app 的 TestAdminOpRoutesExistOnAdminEngine/api_token_gate）：
// 登录与会话、管理员自己的口令与两步验证、改别人的口令与登录邮箱、签发或回明文密钥与卡密的接口；另加令牌管理本身、
// MCP 入口（不许套娃）与实时推送（长连接）。写请求的正文里有非空的密钥类字段（口令、secret、token、key…）也拒：
// 密钥只能由管理员自己在后台填，不经过 AI。

// apiTokenRefusedPrefixes 是一律拒绝的路由模板前缀（去掉 /v1）：等于它或以「它/」开头的都算。
var apiTokenRefusedPrefixes = []string{"/auth", "/me", "/api-tokens", "/mcp", "/events"}

// apiTokenRefused 是一律拒绝的单条路由（方法 + 去掉 /v1 的模板）。
var apiTokenRefused = map[string]bool{
	"POST /users/:id/reset-password":           true, // 改账号口令（管理员账号也走这条）
	"POST /users/:id/two-factor/reset":         true, // 关账号的两步验证
	"POST /users/:id/email":                    true, // 改登录邮箱
	"POST /servers/:id/bootstrap-token":        true, // 签节点接入令牌，响应里就是密钥
	"POST /nodes/reality-keypair":              true, // 生成私钥，响应里就是密钥
	"POST /doh-keys":                           true, // 签发 DoH 密钥，响应里就是密钥
	"POST /plugin-hooks":                       true, // 新建 Webhook 不填密钥时自动生成，响应里就是签名密钥
	"POST /gift-cards/:id/codes":               true, // 生成礼品卡码，响应里有明文卡密
	"POST /gift-cards/batches/:id/export":      true, // 礼品卡批次只能导出一次明文卡密
	"GET /users/bulk/generate/jobs/:id/result": true, // 批量生成账号的结果里有明文初始口令
}

// apiTokenReadPosts 是只读令牌也能调的 POST：只数、只渲染，不写库。
var apiTokenReadPosts = map[string]bool{
	"POST /users/bulk/preview":     true,
	"POST /mail/templates/preview": true,
}

// apiTokenSecretFieldPattern 认密钥类字段名（与 routes.json 的 secret_field 同一条）。
const apiTokenSecretFieldPattern = `(^|_)(password|passwd|secret|token|key|apikey|private_key|credentials?|cookie)$`

// apiTokenSecretField 按 Unicode 折叠不分大小写地匹配：encoding/json 绑字段时也这样折叠（ſ 当 s、K 当 k），
// 只用 ToLower 会让「paſſword」这种键躲过检查、却照样绑进 Password。
var apiTokenSecretField = regexp.MustCompile(`(?i)` + apiTokenSecretFieldPattern)

// APITokenRouteRefused 报告令牌能不能调这条路由（方法 + 去掉 /v1 的 gin 模板），不看令牌范围。
func APITokenRouteRefused(method, route string) bool {
	if apiTokenRefused[method+" "+route] {
		return true
	}
	for _, p := range apiTokenRefusedPrefixes {
		if route == p || strings.HasPrefix(route, p+"/") {
			return true
		}
	}
	return false
}

// apiTokenSupportRoutes 是客服令牌能调的全部路由：列工单、读工单、回复、改状态（MCP 里写死只能转人工）。
// 工单正文是客户写的，可能夹带骗 AI 的指令，所以这里是放行名单、不是拒绝名单，新加的后台接口缺省都调不了。
var apiTokenSupportRoutes = map[string]bool{
	"GET /tickets":             true,
	"GET /tickets/:id":         true,
	"POST /tickets/:id/reply":  true,
	"POST /tickets/:id/status": true,
}

// APITokenAllowed 报告某个范围的令牌能不能调这条路由（方法 + 去掉 /v1 的 gin 模板）；不认识的范围一律不能。
func APITokenAllowed(scope, method, route string) bool {
	if APITokenRouteRefused(method, route) {
		return false
	}
	switch scope {
	case authn.ScopeWrite:
		return true
	case authn.ScopeRead:
		return APITokenReadAllowed(method, route)
	case authn.ScopeSupport:
		return apiTokenSupportRoutes[method+" "+route]
	default:
		return false
	}
}

// APITokenReadAllowed 报告只读令牌能不能调这条路由。
func APITokenReadAllowed(method, route string) bool {
	return method == http.MethodGet || method == http.MethodHead || apiTokenReadPosts[method+" "+route]
}

// APITokenGate 是后台引擎的引擎级中间件，排在 DomainGuard 之后：令牌发起的请求按上面三张表与令牌范围放行或回 403。
// 没匹配到路由的（FullPath 为空）放过去，由 404 / 405 处理。
func (h *Handler) APITokenGate() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := authn.FromGin(c)
		if !ok || p.TokenScope == "" || c.FullPath() == "" {
			c.Next()
			return
		}
		method := c.Request.Method
		route := strings.TrimPrefix(c.FullPath(), "/v1")
		if APITokenRouteRefused(method, route) {
			httpx.Fail(c, errs.Newf(errs.Forbidden, "这个接口不对 AI 运维令牌开放，请管理员在后台操作"))
			return
		}
		if !APITokenAllowed(p.TokenScope, method, route) {
			msg := "这个令牌没有调用此接口的权限"
			if p.TokenScope == authn.ScopeRead {
				msg = "只读令牌不能改动数据"
			}
			httpx.Fail(c, errs.Newf(errs.Forbidden, msg))
			return
		}
		if APITokenReadAllowed(method, route) {
			c.Next()
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, httpx.MaxBodyBytes))
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		if len(bytes.TrimSpace(body)) > 0 {
			var v any
			if json.Unmarshal(body, &v) == nil && carriesSecret(v) {
				httpx.Fail(c, errs.Newf(errs.Forbidden, "请求里有密钥类字段：密钥只能由管理员在后台填写"))
				return
			}
		}
		c.Next()
	}
}

// carriesSecret 报告 JSON 里任何一层有没有键名像密钥、值又不是空（null、空串、false、空数组或对象）的字段。
func carriesSecret(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if apiTokenSecretField.MatchString(k) && !emptyJSON(val) {
				return true
			}
			if carriesSecret(val) {
				return true
			}
		}
	case []any:
		for _, e := range t {
			if carriesSecret(e) {
				return true
			}
		}
	}
	return false
}

func emptyJSON(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case bool:
		return !t
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

//go:build dev

package handler

// 开发构建专用（-tags dev，正式构建与发布包里没有这个文件）：GET /__dev/login[/:email] 一键登录，由 app 的 dev 装配挂到根路径。
// 建会话交给 service.DevLogin；这里只取参数、写 refresh cookie，回一页小 HTML：
// 写上前端的「有会话」标志（localStorage 的 pandora-<app>-session，前端靠它在冷启动时用 cookie 换访问令牌），再跳到 to。
// 回 HTML 不经 httpx：forbidigo 白名单按文件放行这一个文件（tools/depguardgen 模板）。

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/aegispanel/aegis/internal/module/auth/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// DevAuth 是一键登录要的 auth service 方法；*service.Service 在开发构建里实现它。
type DevAuth interface {
	DevLogin(ctx context.Context, audience, email string) (service.Tokens, error)
}

var _ DevAuth = (*service.Service)(nil)

// devLoginPage 写会话标志后跳转；邮箱与去向经 html/template 转义（脚本里按 JS 字符串转义）。
var devLoginPage = template.Must(template.New("dev-login").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><title>开发登录</title></head>
<body><p>已以 {{.Email}} 登录{{.Side}}，正在跳转到 <a href="{{.To}}">{{.To}}</a> …</p>
<script>try { localStorage.setItem({{.HintKey}}, "1") } catch (e) {} location.replace({{.To}})</script>
</body></html>
`))

// DevLogin 返回一键登录的处理器：aud 是登录域，defaultEmail 是没给 :email 时用的种子账号。
// 查询参数 to 是登录后去哪（只收站内路径，缺省 /）。
func DevLogin(svc DevAuth, opt Options, aud, defaultEmail string) gin.HandlerFunc {
	h := &Handler{opt: opt}
	app, side := "customer", "用户端"
	if aud == authn.AudienceAdmin {
		app, side = "admin", "后台"
	}
	return func(c *gin.Context) {
		email := strings.TrimSpace(c.Param("email"))
		if email == "" {
			email = defaultEmail
		}
		to := c.DefaultQuery("to", "/")
		if !sameSitePath(to) {
			httpx.Fail(c, errs.Invalid(map[string]string{"to": "只收站内路径，如 / 或 /#/subs"}))
			return
		}
		t, err := svc.DevLogin(c.Request.Context(), aud, email)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		h.setRefreshCookie(c, aud, t.Refresh, t.RefreshExpires)
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Status(http.StatusOK)
		_ = devLoginPage.Execute(c.Writer, map[string]string{
			"Email": email, "Side": side, "To": to, "HintKey": "pandora-" + app + "-session",
		})
	}
}

// sameSitePath 判断 to 是不是本站的路径：浏览器解析 URL 前会删掉制表符与换行、把反斜杠当斜杠，
// 所以先整串拒掉空白、控制字符与反斜杠（/\t/x 会变成 //x），再按 URL 解析，要求没有 scheme 与 host、以单个 / 开头。
func sameSitePath(to string) bool {
	if to == "" || strings.ContainsFunc(to, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '\\' }) {
		return false
	}
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.User != nil {
		return false
	}
	return strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//")
}

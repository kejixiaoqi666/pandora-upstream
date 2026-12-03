package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

type fakePolicy struct{ on bool }

func (f fakePolicy) RequireIPv4() bool                              { return f.on }
func (fakePolicy) RejectIPv6(context.Context, string, string, bool) {}

func TestRequireIPv4(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := func(on bool, ip, method, path string, authed bool) int {
		e := gin.New()
		e.Use(httpx.Errors(), func(c *gin.Context) {
			c.Request = c.Request.WithContext(reqmeta.With(c.Request.Context(), reqmeta.Meta{IP: ip}))
			if authed {
				authn.Set(c, authn.Principal{Audience: authn.AudiencePublic})
			}
		}, requireIPv4(fakePolicy{on}))
		e.Any("/*p", func(c *gin.Context) { c.Status(http.StatusOK) })
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w.Code
	}
	cases := []struct {
		name   string
		on     bool
		ip     string
		method string
		path   string
		authed bool
		want   int
	}{
		{"关着不拦", false, "2001:db8::1", "POST", "/v1/auth/login", false, 200},
		{"IPv6 登录被拒", true, "2001:db8::1", "POST", "/v1/auth/login", false, 403},
		{"IPv6 注册被拒", true, "2001:db8::1", "POST", "/v1/auth/register/start", false, 403},
		{"IPv6 已登录被拒", true, "2001:db8::1", "GET", "/v1/me", true, 403},
		{"IPv6 匿名读取放行", true, "2001:db8::1", "GET", "/v1/sub/abc", false, 200},
		{"IPv6 匿名 GET auth 下放行", true, "2001:db8::1", "GET", "/v1/auth/captcha", false, 200},
		{"IPv4 登录放行", true, "203.0.113.5", "POST", "/v1/auth/login", false, 200},
		{"IPv4 映射地址按 IPv4", true, "::ffff:203.0.113.5", "POST", "/v1/auth/login", false, 200},
		{"没有 IP 放行", true, "", "POST", "/v1/auth/login", false, 200},
	}
	for _, tc := range cases {
		if got := run(tc.on, tc.ip, tc.method, tc.path, tc.authed); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}

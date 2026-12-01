//go:build dev

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/auth/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

type fakeDevAuth struct{ calls []string }

func (f *fakeDevAuth) DevLogin(_ context.Context, aud, email string) (service.Tokens, error) {
	f.calls = append(f.calls, aud+" "+email)
	return service.Tokens{Refresh: "sid.0.secret", RefreshExpires: time.Now().Add(time.Hour)}, nil
}

func devLoginEngine(f *fakeDevAuth, aud string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.Errors())
	h := DevLogin(f, Options{}, aud, "user@example.test")
	e.GET("/__dev/login", h)
	e.GET("/__dev/login/:email", h)
	return e
}

func devGet(e *gin.Engine, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w
}

// 去向只收站内路径：站外的在建会话之前就拒掉（不留开放跳转）。
func TestDevLoginRejectsOffsiteRedirect(t *testing.T) {
	f := &fakeDevAuth{}
	e := devLoginEngine(f, authn.AudiencePublic)
	for _, to := range []string{
		"//evil.example", `/\evil.example`, "https://evil.example/", "evil", "javascript:alert(1)",
		// 浏览器解析 URL 前会删掉制表符与换行：/\t/x 变成 //x（审查 O1 第 4 条实测跳到站外）
		"/\t/example.org/", "/\n/example.org/", "/\r/example.org/", "/ /example.org/", "/#/a\\b", "/\x00/x",
		// 三条以上斜杠：url.Parse 当成主机为空的路径放过，浏览器却跳到 evil.example（第二轮审查：只靠单斜杠约束挡，要有用例钉住）
		"///evil.example/", "////evil.example",
	} {
		if w := devGet(e, "/__dev/login?to="+url.QueryEscape(to)); w.Code < 400 || w.Code >= 500 {
			t.Errorf("to=%q 得到 %d，应被拒（4xx）", to, w.Code)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("站外去向不该建会话：%v", f.calls)
	}
	// 对照：站内的 hash 路由照常放行
	for _, to := range []string{"/", "/#/subs", "/#/users/list?q=a"} {
		if w := devGet(e, "/__dev/login?to="+url.QueryEscape(to)); w.Code != http.StatusOK {
			t.Errorf("站内去向 %q 得到 %d，应放行", to, w.Code)
		}
	}
}

// 成功：写 refresh cookie（与口令登录同一个 cookie），页面写对应端的会话标志再跳转；邮箱进页面前已转义。
func TestDevLoginSetsCookieAndHint(t *testing.T) {
	f := &fakeDevAuth{}
	e := devLoginEngine(f, authn.AudienceAdmin)
	w := devGet(e, "/__dev/login/"+url.PathEscape("<i>x@example.test")+"?to="+url.QueryEscape("/#/users"))
	if w.Code != http.StatusOK || len(f.calls) != 1 || f.calls[0] != authn.AudienceAdmin+" <i>x@example.test" {
		t.Fatalf("code=%d calls=%v", w.Code, f.calls)
	}
	cookie := w.Header().Get("Set-Cookie")
	if !strings.Contains(cookie, "sid.0.secret") || !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "Path=/v1/auth") {
		t.Fatalf("refresh cookie 不对：%s", cookie)
	}
	body := w.Body.String()
	for _, want := range []string{`"pandora-admin-session"`, `location.replace("/#/users")`, "&lt;i&gt;x@example.test"} {
		if !strings.Contains(body, want) {
			t.Errorf("页面缺 %s：\n%s", want, body)
		}
	}
	if strings.Contains(body, "<i>x") {
		t.Fatal("邮箱没转义")
	}
}

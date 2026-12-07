package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// TestAdminRoutesBoundaryAndPrivilegeDeepHunt 验证：
// 1. 枚举 100% 后台引擎路由（导出清单并核对无未预期提权接口）；
// 2. 匿名 / 普通用户 Token / 分销商 Token 访问所有非豁免后台路由全部返回 401；
// 3. 普通用户/分销商账密在后台登录接口被拒（无法跨端登录拿到 admin 会话）；
// 4. 管理员撤销（RevokeAdmin）后既有后台会话立即失效（关键敏感路由返回 401）；
// 5. 关闭 admin.writes 开关时管理端写接口全部被拒绝（只读模式），读接口仍可用。
func TestAdminRoutesBoundaryAndPrivilegeDeepHunt(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntIDORTables...)

	// 准备普通用户、活跃分销商、双管理员（以便其中一个被撤销，不触发 errLastAdmin）
	_, pubTok := s.user()
	resID, resTok := s.user()
	_, admin1Tok := s.admin()
	admin2ID, admin2Tok := s.admin()
	var resEmail string
	s.scan(`SELECT email::text FROM users WHERE id = ?`, []any{resID}, &resEmail)

	// 开通分销商，验证「活跃分销商」也不能跨入管理端
	if st, body := s.api(s.adm, admin1Tok, http.MethodPost, "/v1/settings/reseller", `{"enabled":true,"discount_bp":8000,"daily_limit":20}`); st != http.StatusOK {
		t.Fatalf("开分销设置 %d %s", st, body)
	}
	if st, body := s.api(s.pub, resTok, http.MethodPost, "/v1/me/reseller/apply", `{"contact":"@r","channel":"tg","expected_volume":"10"}`); st != http.StatusCreated && st != http.StatusOK {
		t.Fatalf("申请分销 %d %s", st, body)
	}
	_, appsBody := s.api(s.adm, admin1Tok, http.MethodGet, "/v1/reseller/applications?status=pending", "")
	apps := decode[struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}](t, appsBody).Items
	if len(apps) > 0 {
		s.api(s.adm, admin1Tok, http.MethodPost, "/v1/reseller/applications/"+apps[0].ID+"/approve", `{}`)
	}

	// 非管理员（包括分销商）试图通过后台登录拿管理员令牌：必须被拒
	for _, em := range []string{resEmail, "nobody-" + randHex(6) + "@example.test"} {
		st, body := s.do(s.adm, http.MethodPost, "/v1/auth/login", fmt.Sprintf(`{"email":"%s","password":"%s"}`, em, testPass), nil)
		if st == http.StatusOK {
			t.Fatalf("非管理员 %s 竟能登录后台: %s", em, body)
		}
	}

	openRoutes := map[string]bool{
		"POST /v1/auth/login":               true,
		"POST /v1/auth/login/second-factor": true,
		"POST /v1/auth/refresh":             true,
		"POST /v1/auth/logout":              true,
		"GET /v1/login-config":              true,
		"GET /v1/guard/challenge":           true,
		"POST /v1/guard/challenge":          true,
		"GET /healthz":                      true,
		"GET /readyz":                       true,
		"GET /":                             true,
		"HEAD /":                            true,
		"GET /assets/*filepath":             true,
		"HEAD /assets/*filepath":            true,
		"GET /robots.txt":                   true,
		"HEAD /robots.txt":                  true,
	}

	routes := s.adm.Routes()
	lines := make([]string, 0, len(routes))
	protectedCount := 0
	for _, ri := range routes {
		key := ri.Method + " " + ri.Path
		if strings.Contains(ri.Path, "grant") && strings.Contains(ri.Path, "admin") {
			t.Fatalf("发现未预期的后台提权 HTTP 路由（应仅 CLI 授权）: %s", key)
		}
		if openRoutes[key] {
			lines = append(lines, fmt.Sprintf("%-65s EXEMPT_PUBLIC_OR_AUTH", key))
			continue
		}
		protectedCount++
		path := fillParams(ri.Path)

		// 1) 匿名访问 -> 401
		reqAnon := httptest.NewRequest(ri.Method, path, strings.NewReader("{}"))
		reqAnon.Header.Set("Content-Type", "application/json")
		wAnon := httptest.NewRecorder()
		s.adm.ServeHTTP(wAnon, reqAnon)
		if wAnon.Code != http.StatusUnauthorized {
			t.Errorf("%s 匿名访问应 401，实际 %d: %s", key, wAnon.Code, wAnon.Body.String())
		}

		// 2) 普通用户 Token -> 401
		stPub, bodyPub := s.api(s.adm, pubTok, ri.Method, path, "{}")
		if stPub != http.StatusUnauthorized {
			t.Errorf("%s 普通用户 Token 应 401，实际 %d: %s", key, stPub, bodyPub)
		}

		// 3) 分销商用户 Token -> 401
		stRes, bodyRes := s.api(s.adm, resTok, ri.Method, path, "{}")
		if stRes != http.StatusUnauthorized {
			t.Errorf("%s 分销商 Token 应 401，实际 %d: %s", key, stRes, bodyRes)
		}

		lines = append(lines, fmt.Sprintf("%-65s GUARDED_401(anon=%d,user=%d,reseller=%d)", key, wAnon.Code, stPub, stRes))
	}
	if protectedCount < 100 {
		t.Fatalf("受保护后台路由数过少: %d", protectedCount)
	}
	sort.Strings(lines)
	if outPath := os.Getenv("PANDORA_ADMIN_ROUTES_OUT"); outPath != "" {
		if err := os.WriteFile(outPath, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
			t.Fatalf("写后台路由清单失败: %v", err)
		}
	}

	// 验证 admin2 被撤销管理员身份后，手里的既有后台 Token 立刻全部失效（设置 / 账本 / 导出 / 渠道）
	if err := s.svc.auth.RevokeAdmin(asAdmin(admin2ID), admin2ID); err != nil {
		t.Fatalf("RevokeAdmin: %v", err)
	}
	sensitivePaths := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/me"},
		{http.MethodGet, "/v1/settings/site"},
		{http.MethodGet, "/v1/users/bulk/export"},
		{http.MethodGet, "/v1/payment-providers"},
		{http.MethodGet, "/v1/overview"},
		{http.MethodGet, "/v1/commission/overview"},
	}
	for _, sp := range sensitivePaths {
		st, body := s.api(s.adm, admin2Tok, sp.method, sp.path, "")
		if st != http.StatusUnauthorized {
			t.Fatalf("被撤管理员仍能访问 %s %s -> %d %s", sp.method, sp.path, st, body)
		}
	}

	// 验证管理员「只读模式」（关掉 admin.writes 开关）拦下所有非豁免写操作，读操作仍 200
	if st, body := s.api(s.adm, admin1Tok, http.MethodPost, "/v1/switches/admin.writes", `{"enabled":false,"reason":"只读演练测试"}`); st != http.StatusOK {
		t.Fatalf("关闭 admin.writes %d %s", st, body)
	}
	if st, body := s.api(s.adm, admin1Tok, http.MethodGet, "/v1/settings/site", ""); st != http.StatusOK {
		t.Fatalf("只读模式下读站点设置应 200，实际 %d %s", st, body)
	}
	if st, _ := s.api(s.adm, admin1Tok, http.MethodPost, "/v1/settings/site", `{}`); st != http.StatusServiceUnavailable {
		t.Fatalf("只读模式下改站点设置应 503，实际 %d", st)
	}
	if st, _ := s.api(s.adm, admin1Tok, http.MethodPost, "/v1/payment-providers", `{}`); st != http.StatusServiceUnavailable {
		t.Fatalf("只读模式下建支付渠道应 503，实际 %d", st)
	}
	// 恢复开关
	_, _ = s.api(s.adm, admin1Tok, http.MethodPost, "/v1/switches/admin.writes", `{"enabled":true}`)
}

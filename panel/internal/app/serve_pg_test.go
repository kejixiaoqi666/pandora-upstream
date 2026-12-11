package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
)

// 后台不分权限，登录检查是唯一的门：后台引擎上除登录、续期、登出、探活和前端静态页面外，每条路由匿名访问都必须 401。
// 新模块漏挂 RequireAuth 时这里会红。要连库（写开关闸门读库），只在 CI 跑。
func TestAdminRoutesRequireLogin(t *testing.T) {
	d := testkit.DB(t)
	_, rdb := testkit.Redis(t)
	r := &runtime{cfg: testConfig(t), log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	hub := realtime.NewHub(nil, nil, 100)
	_, adminEng, _ := newEngines(r, svc, hub, metrics.NewHTTP(prometheus.NewRegistry()))

	open := map[string]bool{
		"POST /v1/auth/login": true,
		// 两步验证第二步：还没有令牌，凭第一步给的一次性凭证（5 分钟、试 5 次即作废）换会话
		"POST /v1/auth/login/second-factor": true,
		"POST /v1/auth/refresh":             true,
		"POST /v1/auth/logout":              true,
		// 登录页登录前要知道开没开人机验证：只回服务商与 site key（site key 本来就印在页面上），不含 secret
		"GET /v1/login-config": true,
		// 人机验证挑战：被要求验证的人正是进不了登录的人，所以不登录；只回服务商与 site key，令牌核对失败回 422
		"GET /v1/guard/challenge":  true,
		"POST /v1/guard/challenge": true,
		// 前端报错上报（clientlog）：登录页、会话恢复里崩了也要能报；只写脱敏后的日志，按 IP 与全站限流
		"POST /v1/client-errors": true,
		"GET /healthz":           true,
		"GET /readyz":            true,
		// 前端静态页面（pkg/webapp）匿名可取，数据经下面带登录检查的 /v1 接口拉
		"GET /":                  true,
		"HEAD /":                 true,
		"GET /assets/*filepath":  true,
		"HEAD /assets/*filepath": true,
		// robots.txt 正文固定（恒为整站 Disallow），不含任何数据
		"GET /robots.txt":  true,
		"HEAD /robots.txt": true,
	}
	checked := 0
	for _, ri := range adminEng.Routes() {
		key := ri.Method + " " + ri.Path
		if open[key] {
			continue
		}
		path := fillParams(ri.Path)
		req := httptest.NewRequest(ri.Method, path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		adminEng.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s 匿名访问得 %d，应 401：%s", key, w.Code, w.Body.String())
		}
		checked++
	}
	if checked < 20 {
		t.Fatalf("只检查了 %d 条后台路由，路由表不对", checked)
	}
}

// fillParams 把路由模板里的 :id、*path 换成可用的值。
func fillParams(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if strings.HasPrefix(s, ":") || strings.HasPrefix(s, "*") {
			parts[i] = "00000000-0000-4000-8000-000000000001"
		}
	}
	// gin 路由里字面冒号写成 `\:`（如 status\:batch），真实请求路径里是 `:`
	return strings.ReplaceAll(strings.Join(parts, "/"), `\:`, ":")
}

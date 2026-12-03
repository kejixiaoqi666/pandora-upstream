package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// 后台的写接口都要先登录、再过幂等键：重试（网络抖动、连点两下）不会把名单、案件快照、审计记两遍。
// 不挂幂等键的写方法只有下面两类，新加路由时照这张表对一遍。
var adminWritesWithoutIdempotency = map[string]string{
	"POST /v1/guard/simulate":   "只读：拿一份没保存的设置对历史拉取重算，不写库、不写审计",
	"POST /v1/guard/trace-mark": "只读：按订阅里的溯源标记反查账号，用 POST 只为不让标记进访问日志；挂幂等键会把带邮箱的响应录进幂等表",
	"POST /v1/guard/challenge":  "不要登录的人机验证挑战，幂等键要求已登录的账号；它按来源限流（challenge_test.go）",
}

func TestAdminWritesRequireAuthThenIdempotency(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const stopped = http.StatusTeapot
	var order []string
	scopes := map[string]int{}
	kit := route.Kit{
		RequireAuth: func(c *gin.Context) { order = append(order, "auth"); c.Next() },
		Idempotency: func(scope string) gin.HandlerFunc {
			scopes[scope]++
			return func(c *gin.Context) { order = append(order, "idem"); c.AbortWithStatus(stopped) }
		},
		Switch: func(string) gin.HandlerFunc { return func(c *gin.Context) { c.Next() } },
	}
	e := gin.New()
	New(service.New(nil, nil, nil), nil).RegisterAdmin(e.Group("/v1"), kit)

	writes := 0
	for _, ri := range e.Routes() {
		switch ri.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			continue
		}
		key := ri.Method + " " + ri.Path
		if _, ok := adminWritesWithoutIdempotency[key]; ok {
			continue
		}
		writes++
		// 路径参数填一个合法的 UUID，免得还没到幂等中间件就 404
		path := ri.Path
		for _, seg := range strings.Split(ri.Path, "/") {
			if strings.HasPrefix(seg, ":") {
				path = strings.Replace(path, seg, "00000000-0000-7000-8000-000000000001", 1)
			}
		}
		order = order[:0]
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(ri.Method, path, strings.NewReader("{}")))
		if w.Code != stopped {
			t.Errorf("%s 没挂幂等键（得到 %d）：写接口都要 k.Idempotency，确实不需要的写进 adminWritesWithoutIdempotency 并说明理由", key, w.Code)
			continue
		}
		if strings.Join(order, ",") != "auth,idem" {
			t.Errorf("%s 的中间件顺序是 %v，应先登录再幂等", key, order)
		}
	}
	if writes == 0 {
		t.Fatal("一条写路由都没检查到")
	}
	// 每条路由用自己的 scope：共用的话同一个键在两条路由上会被当成重放
	for scope, n := range scopes {
		if n != 1 {
			t.Errorf("幂等 scope %q 被 %d 条路由共用", scope, n)
		}
	}
	for key := range adminWritesWithoutIdempotency {
		found := false
		for _, ri := range e.Routes() {
			if ri.Method+" "+ri.Path == key {
				found = true
			}
		}
		if !found {
			t.Errorf("豁免表里的 %s 已经不是一条路由，把它删掉", key)
		}
	}
}

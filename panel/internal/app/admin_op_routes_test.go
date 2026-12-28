package app

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	authh "github.com/aegispanel/aegis/internal/module/auth/handler"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// prod-admin skill 的 admin-op.sh 按 routes.json 给生产后台的写操作分类：路由改了名，白名单的条目会悄悄失效
// （或拒绝的条目拦不住新路由），所以这里核对每条模板在后台引擎上真有；带参数的白名单模板不能被同方法、更具体的路由盖住
// （否则具体路径按白名单算 free，gin 却把它交给另一条路由）。
func TestAdminOpRoutesExistOnAdminEngine(t *testing.T) {
	raw, err := os.ReadFile("../../../.agents/skills/prod-admin/routes.json")
	if err != nil {
		t.Fatal(err)
	}
	type entry struct{ Method, Route string }
	var table struct {
		Free       []entry `json:"free"`
		ReadPost   []entry `json:"read_post"`
		Refuse     []entry `json:"refuse"`
		ReplaySafe []entry `json:"replay_safe"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Free) == 0 || len(table.ReadPost) == 0 || len(table.Refuse) == 0 || len(table.ReplaySafe) == 0 {
		t.Fatal("routes.json 缺 free、read_post、refuse 或 replay_safe")
	}

	cfg := testConfig(t)
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = rdb.Close() })
	svc, err := buildServices(&runtime{cfg: cfg, log: zap.NewNop(), redis: rdb})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	_, adminEng, _ := newEngines(&runtime{cfg: cfg, log: zap.NewNop(), redis: rdb}, svc, realtime.NewHub(nil, nil, 100), metrics.NewHTTP(prometheus.NewRegistry()))
	var routes []entry
	for _, ri := range adminEng.Routes() {
		if p, ok := strings.CutPrefix(ri.Path, "/v1"); ok {
			routes = append(routes, entry{ri.Method, p})
		}
	}

	exists := func(e entry) bool {
		for _, r := range routes {
			if e.Method != "*" && r.Method != e.Method {
				continue
			}
			if prefix, ok := strings.CutSuffix(e.Route, "*rest"); ok {
				if strings.HasPrefix(r.Route, prefix) {
					return true
				}
			} else if r.Route == e.Route {
				return true
			}
		}
		return false
	}
	for _, e := range append(append(append(append([]entry{}, table.Free...), table.ReadPost...), table.Refuse...), table.ReplaySafe...) {
		if !exists(e) {
			t.Errorf("routes.json 里的 %s %s 在后台引擎上没有：路由改名了就同步改 routes.json（和 prod-admin 的配方）", e.Method, e.Route)
		}
	}
	for _, e := range append(append([]entry{}, table.Free...), table.ReadPost...) {
		for _, r := range routes {
			if r.Method == e.Method && r.Route != e.Route && shadows(r.Route, e.Route) {
				t.Errorf("白名单的 %s %s 会把 %s %s 的请求也算进来：改成更具体的模板", e.Method, e.Route, r.Method, r.Route)
			}
		}
	}

	// AI 运维令牌照同一张表拒：refuse 盖到的每条真路由令牌都调不了，read_post 只读令牌能调（密钥字段的正则在 auth/handler 的测试里核）
	t.Run("api_token_gate", func(t *testing.T) {
		for _, e := range table.Refuse {
			for _, r := range routes {
				if !exists(e) || (e.Method != "*" && r.Method != e.Method) {
					continue
				}
				prefix, wild := strings.CutSuffix(e.Route, "*rest")
				if (wild && strings.HasPrefix(r.Route, prefix)) || r.Route == e.Route {
					if !authh.APITokenRouteRefused(r.Method, r.Route) {
						t.Errorf("routes.json 拒绝的 %s %s 对 AI 运维令牌没拒：加进 auth/handler/api_token_gate.go", r.Method, r.Route)
					}
				}
			}
		}
		for _, e := range table.ReadPost {
			if !authh.APITokenScopeAllows(authn.ScopeRead, e.Method, e.Route) {
				t.Errorf("routes.json 的只读 POST %s %s 只读令牌调不了", e.Method, e.Route)
			}
		}
	})
}

// shadows 判断路由 r 是否和模板 tmpl 段数相同、能接住同样的具体路径、且在 tmpl 是参数的段上是固定字面（gin 先匹配字面）。
func shadows(r, tmpl string) bool {
	rs, ts := strings.Split(r, "/"), strings.Split(tmpl, "/")
	if len(rs) != len(ts) {
		return false
	}
	more := false
	for i := range rs {
		rp, tp := isParam(rs[i]), isParam(ts[i])
		switch {
		case !rp && !tp && rs[i] != ts[i]:
			return false
		case !rp && tp:
			more = true
		}
	}
	return more
}

func isParam(seg string) bool { return strings.HasPrefix(seg, ":") || strings.HasPrefix(seg, "*") }

package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"
)

// 旧版订阅地址 /api/v1/client/subscribe 在装配好的公开引擎上：开关关着时，任何方法（含 PROPFIND、FOO 这类非标准方法）
// 的响应都与一条没注册的路径逐字节相同（状态码、全部响应头、正文），没有 405、没有 Allow 头；
// 开关开着时只有 GET 进拉取（令牌不对回伪装页，与没注册的路径不同），别的方法照旧与没注册的路径相同。
// 要连库（开关读库），只在 CI 跑。
func TestLegacyLinkIndistinguishableWhenOff(t *testing.T) {
	d := testkit.DB(t)
	_, rdb := testkit.Redis(t)
	r := &runtime{cfg: testConfig(t), log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	pub, _, _ := newEngines(r, svc, realtime.NewHub(nil, nil, 100), metrics.NewHTTP(prometheus.NewRegistry()))

	ctx := context.Background()
	setSwitch := func(on bool) {
		t.Helper()
		if err := svc.settings.SetSwitch(ctx, service.SwitchReleaseLegacyLink, on, map[bool]string{false: "测试关回去"}[on]); err != nil {
			t.Fatal(err)
		}
	}
	setSwitch(false)
	t.Cleanup(func() { setSwitch(false) })

	// 令牌用重复字符拼出来：长度合法即可，字面量别长得像真密钥（gitleaks）
	query := "?token=" + strings.Repeat("ab", 16)
	legacy, absent := "/api/v1/client/subscribe"+query, "/api/v1/client/absent"+query
	do := func(method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req.Header.Set("X-Real-IP", "192.0.2.10")
		// 请求号固定，两次响应才能逐字节比（请求号会回显在头与错误信封里）
		req.Header.Set("X-Request-ID", "018f0000-0000-7000-8000-00000000abcd")
		w := httptest.NewRecorder()
		pub.ServeHTTP(w, req)
		return w
	}
	same := func(a, b *httptest.ResponseRecorder) bool {
		if a.Code != b.Code || a.Body.String() != b.Body.String() || len(a.Header()) != len(b.Header()) {
			return false
		}
		for k, v := range a.Header() {
			if strings.Join(v, "\n") != strings.Join(b.Header()[k], "\n") {
				return false
			}
		}
		return true
	}
	methods := []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete,
		http.MethodPatch, http.MethodOptions, "PROPFIND", "FOO"}

	for _, m := range methods {
		got, want := do(m, legacy), do(m, absent)
		if got.Code != http.StatusNotFound || got.Header().Get("Allow") != "" || !same(got, want) {
			t.Errorf("关着 %s：%d %v %q；没注册的路径 %d %v %q", m, got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
		}
	}

	setSwitch(true)
	if got, want := do(http.MethodGet, legacy), do(http.MethodGet, absent); same(got, want) {
		t.Fatalf("开着时 GET 应进拉取（令牌不对回伪装页），却与没注册的路径相同：%d %q", got.Code, got.Body)
	}
	for _, m := range methods[1:] {
		if got, want := do(m, legacy), do(m, absent); !same(got, want) {
			t.Errorf("开着 %s：%d %q；没注册的路径 %d %q", m, got.Code, got.Body, want.Code, want.Body)
		}
	}
}

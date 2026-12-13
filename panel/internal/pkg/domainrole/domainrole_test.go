package domainrole

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestClassify(t *testing.T) {
	cases := map[string]Role{
		"/":                                           Site,
		"/assets/app.js":                              Site,
		"/v1/auth/login":                              Site,
		"/v1/sub-probe":                               Subscription,
		"/api/v1/client/subscribe":                    Subscription,
		"/api/v1/client/subscribe/x":                  Site,
		"/v1/sub-probe/frame":                         Site,
		"/pdnd/install.sh":                            Node,
		"/v1/webhooks/payments/epay":                  Payment,
		"/v1/webhooks/payments":                       Site,
		"/v1/webhooks":                                Site,
		"/pdnd/bin/pdnd-linux-amd":                    Node,
		"/0123456789ab/tok_en-16xxxxxxxxxx":           Subscription,
		"/0123456789ab/tok_en-16xxxxxxxxxx.yaml":      Subscription,
		"/0123456789ab/tok_en-16xxxxxxxxxx/dns-query": Subscription,
		"/0123456789ab/tok_en-16xxxxxxxxxx/e":         Subscription,
		"/0123456789ab/tok/other":                     Site,
		"/0123456789a/tok":                            Site,
		"/0123456789ZZ/tok":                           Site,
		"/0123456789ab/":                              Site,
		"/redeem":                                     Subscription,
		"/v1/redeem":                                  Subscription,
		"/v1/redeem/holder/rotate":                    Subscription,
		"/redeemx":                                    Site,
		"/v1/redeemx":                                 Site,
	}
	for p, want := range cases {
		if got := Classify(p); got != want {
			t.Errorf("%s：应为 %v，得到 %v", p, want, got)
		}
	}
}

func TestHostOf(t *testing.T) {
	for in, want := range map[string]string{
		"https://Panel.Example.test/": "panel.example.test",
		"panel.example.test:8443":     "panel.example.test",
		"[::1]:9000":                  "::1",
		"EXAMPLE.test.":               "example.test",
		"":                            "",
	} {
		if got := HostOf(in); got != want {
			t.Errorf("%q：应为 %q，得到 %q", in, want, got)
		}
	}
}

func TestAllowSeparatedAndShared(t *testing.T) {
	sep := &Hosts{Site: Set("https://www.example.test"), Subscription: Set("https://sub.example.test"), Node: Set("https://node.example.test"), Payment: Set("https://pay.example.test")}
	for _, c := range []struct {
		role Role
		host string
		want bool
	}{
		{Site, "www.example.test", true},
		{Site, "sub.example.test", false},
		{Site, "node.example.test:443", false},
		{Subscription, "sub.example.test", true},
		{Subscription, "www.example.test", false},
		{Node, "node.example.test", true},
		{Node, "www.example.test", false},
		{Payment, "pay.example.test", true},
		{Payment, "www.example.test", false},
		{Site, "pay.example.test", false},
		{Site, "127.0.0.1:9000", true}, // 不在任何一类里：放行
		{Subscription, "198.51.100.7", true},
	} {
		if got := sep.Allow(c.role, c.host); got != c.want {
			t.Errorf("%v @ %s：应为 %v", c.role, c.host, c.want)
		}
	}
	one := Set("https://only.example.test")
	same := &Hosts{Site: one, Subscription: one, Node: one, Payment: one}
	for _, r := range []Role{Site, Subscription, Node, Payment} {
		if !same.Allow(r, "only.example.test") {
			t.Errorf("三类是同一个域名时不该拦：%v", r)
		}
	}
}

func TestMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	hosts := &Hosts{Site: Set("www.example.test"), Subscription: Set("sub.example.test"), Node: Set("node.example.test"), Payment: Set("pay.example.test")}
	e := gin.New()
	e.Use(Middleware(func(*gin.Context) *Hosts { return hosts }, func(c *gin.Context) { c.Status(http.StatusNotFound) }))
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	e.GET("/v1/ping", ok)
	e.GET("/pdnd/install.sh", ok)
	e.GET("/v1/webhooks/payments/:code", ok)
	e.GET("/:prefix/:token", ok)
	e.GET("/readyz", ok)

	do := func(host, path string) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		return w.Code
	}
	for _, c := range []struct {
		host, path string
		want       int
	}{
		{"www.example.test", "/v1/ping", 200},
		{"sub.example.test", "/v1/ping", 404},
		{"node.example.test", "/v1/ping", 404},
		{"node.example.test", "/pdnd/install.sh", 200},
		{"www.example.test", "/pdnd/install.sh", 404},
		{"sub.example.test", "/0123456789ab/tokentokentoken1", 200},
		{"www.example.test", "/0123456789ab/tokentokentoken1", 404},
		{"pay.example.test", "/v1/webhooks/payments/epay", 200},
		{"www.example.test", "/v1/webhooks/payments/epay", 404},
		{"pay.example.test", "/v1/ping", 404},
		{"sub.example.test", "/readyz", 200},
		{"127.0.0.1:9000", "/v1/ping", 200},
	} {
		if got := do(c.host, c.path); got != c.want {
			t.Errorf("%s %s：应为 %d，得到 %d", c.host, c.path, c.want, got)
		}
	}
	// nil 来源 = 不分工
	e2 := gin.New()
	e2.Use(Middleware(func(*gin.Context) *Hosts { return nil }, func(c *gin.Context) { c.Status(http.StatusNotFound) }))
	e2.GET("/v1/ping", ok)
	r := httptest.NewRequest(http.MethodGet, "/v1/ping", nil)
	r.Host = "sub.example.test"
	w := httptest.NewRecorder()
	e2.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("nil 来源不该拦")
	}
}

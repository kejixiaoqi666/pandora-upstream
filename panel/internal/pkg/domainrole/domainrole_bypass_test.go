package domainrole

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestDomainRoleHostBypassResistance(t *testing.T) {
	gin.SetMode(gin.TestMode)
	hosts := &Hosts{
		Site:         Set("https://www.example.test"),
		Subscription: Set("https://sub.example.test", "https://[2001:db8::1]", "https://203.0.113.10"),
		Node:         Set("https://node.example.test"),
		Payment:      Set("https://pay.example.test"),
	}

	e := gin.New()
	e.Use(Middleware(func(*gin.Context) *Hosts { return hosts }, func(c *gin.Context) { c.Status(http.StatusNotFound) }))
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	e.GET("/v1/auth/login", ok)
	e.POST("/v1/webhooks/payments/epay", ok)
	e.GET("/pdnd/install.sh", ok)
	e.GET("/:prefix/:token", ok)

	do := func(host, method, path string, extraHosts ...string) int {
		r := httptest.NewRequest(method, path, nil)
		r.Host = host
		for _, h := range extraHosts {
			r.Header.Add("Host", h)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		return w.Code
	}

	cases := []struct {
		name   string
		host   string
		extra  []string
		method string
		path   string
		want   int
	}{
		{"port_on_sub_blocked_on_site", "sub.example.test:443", nil, http.MethodGet, "/v1/auth/login", 404},
		{"trailing_dot_on_sub_blocked_on_site", "sub.example.test.", nil, http.MethodGet, "/v1/auth/login", 404},
		{"double_trailing_dot_blocked_on_site", "sub.example.test..", nil, http.MethodGet, "/v1/auth/login", 404},
		{"mixed_case_dot_port_blocked_on_site", "SUB.Example.Test.:8443", nil, http.MethodGet, "/v1/auth/login", 404},
		{"ipv6_noncanonical_leading_zero_blocked", "[2001:0db8::1]", nil, http.MethodGet, "/v1/auth/login", 404},
		{"ipv6_noncanonical_expanded_with_port_blocked", "[2001:db8:0:0:0:0:0:1]:443", nil, http.MethodGet, "/v1/auth/login", 404},
		{"ipv4_mapped_ipv6_blocked", "[::ffff:203.0.113.10]:443", nil, http.MethodGet, "/v1/auth/login", 404},
		{"comma_merged_host_blocked", "sub.example.test, www.example.test", nil, http.MethodGet, "/v1/auth/login", 404},
		{"malformed_double_port_blocked", "sub.example.test:443:80", nil, http.MethodGet, "/v1/auth/login", 404},
		{"duplicate_header_hosts_blocked", "www.example.test", []string{"www.example.test", "sub.example.test"}, http.MethodGet, "/v1/auth/login", 404},
		{"valid_ipv6_canonical_allowed_on_sub", "[2001:0db8::1]:443", nil, http.MethodGet, "/0123456789ab/tok0123456789abcdef", 200},
		{"valid_unconfigured_loopback_ipv6_allowed", "[::1]:9000", nil, http.MethodGet, "/v1/auth/login", 200},
		{"valid_unconfigured_loopback_ipv4_allowed", "127.0.0.1:9000", nil, http.MethodGet, "/v1/auth/login", 200},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(tc.host, tc.method, tc.path, tc.extra...); got != tc.want {
				t.Fatalf("%s (%q extra=%v %s %s): got %d, want %d", tc.name, tc.host, tc.extra, tc.method, tc.path, got, tc.want)
			}
		})
	}

	// Raw HTTP/1.1 wire test: duplicate Host headers must be rejected by net/http with 400
	srv := httptest.NewServer(e)
	defer srv.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatalf("dial test server: %v", err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("GET /v1/auth/login HTTP/1.1\r\nHost: www.example.test\r\nHost: sub.example.test\r\nConnection: close\r\n\r\n"))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read duplicate-host response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate wire Host headers: got %d, want 400", resp.StatusCode)
	}
}

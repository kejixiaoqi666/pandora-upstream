package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/config"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/gin-gonic/gin"
	"github.com/hibiken/asynq"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// 装配冒烟：不连库也能建出全部服务与两个引擎（模块间路由重复时 gin 会 panic），关键路由都在。
func TestEnginesRegisterModuleRoutes(t *testing.T) {
	cfg := testConfig(t)
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = rdb.Close() })
	r := &runtime{cfg: cfg, log: zap.NewNop(), redis: rdb}

	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	hub := realtime.NewHub(nil, nil, 100)
	publicEng, adminEng, _ := newEngines(r, svc, hub, metrics.NewHTTP(prometheus.NewRegistry()))

	want := map[*gin.Engine][]string{
		publicEng: {
			"POST /v1/auth/login", "POST /v1/auth/refresh", "POST /v1/auth/logout", "POST /v1/auth/quick-login",
			"POST /v1/auth/register/start", "POST /v1/auth/password-reset/start", "GET /v1/site-config",
			"GET /robots.txt", "HEAD /robots.txt",
		},
		adminEng: {
			"POST /v1/auth/login", "POST /v1/auth/refresh", "GET /v1/me", "GET /v1/users",
			"GET /v1/audit", "GET /v1/switches", "POST /v1/settings/site", "GET /v1/settings/mail",
			"GET /v1/mail/templates", "GET /robots.txt", "HEAD /robots.txt", "GET /v1/login-config",
		},
	}
	for eng, routes := range want {
		have := map[string]bool{}
		for _, ri := range eng.Routes() {
			have[ri.Method+" "+ri.Path] = true
		}
		for _, rt := range routes {
			if !have[rt] {
				t.Errorf("缺路由 %s", rt)
			}
		}
	}
}

// testConfig 是装配测试用的最小配置（开发环境，库与 Redis 地址只占位）。
func testConfig(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv("PANDORA_ENV", "development")
	t.Setenv("PANDORA_DATABASE_URL", "postgres://u:p@127.0.0.1:5432/db")
	t.Setenv("PANDORA_REDIS_URL", "redis://127.0.0.1:6379/0")
	t.Setenv("PANDORA_SECRETS_MASTER_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("PANDORA_AUTH_PUBLIC_JWT_SECRET", strings.Repeat("a", 32))
	t.Setenv("PANDORA_AUTH_ADMIN_JWT_SECRET", strings.Repeat("b", 32))
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestReadPasswordLine(t *testing.T) {
	for in, want := range map[string]string{"pw\n": "pw", "pw\r\n": "pw", "pw": "pw"} {
		got, err := readPasswordLine(strings.NewReader(in))
		if err != nil || got != want {
			t.Fatalf("%q → %q, %v", in, got, err)
		}
	}
	if _, err := readPasswordLine(strings.NewReader("\n")); err == nil {
		t.Fatal("空口令应报错")
	}
}

func TestAdminCommandsAndExitCode(t *testing.T) {
	cmd := newAdminCmd(new(string))
	names := map[string]bool{}
	for _, c := range cmd.Commands() {
		names[c.Name()] = true
	}
	want := []string{"create", "reset-password", "grant", "revoke", "list", "has-admin", "disable-captcha"}
	for _, n := range want {
		if !names[n] {
			t.Errorf("缺子命令 %s", n)
		}
	}
	// 后台不分角色：没有 roles 子命令，create 没有 --role，grant / revoke 只要 --email
	if names["roles"] {
		t.Error("不应再有 roles 子命令")
	}
	for _, c := range cmd.Commands() {
		if c.Flags().Lookup("role") != nil {
			t.Errorf("%s 不应再有 --role", c.Name())
		}
	}
	if exitCode(&exitCodeError{code: exitNoAdministrator}) != 3 || exitCode(errors.New("x")) != 1 {
		t.Fatal("退出码")
	}
}

// refresh cookie 只在生产带 Secure；env 缺省就是 production。
func TestAuthOptionsSecureCookieInProduction(t *testing.T) {
	if !authOptions(&config.Config{Env: config.EnvProduction}).SecureCookie {
		t.Fatal("生产环境 refresh cookie 必须带 Secure")
	}
	if authOptions(&config.Config{Env: config.EnvDevelopment}).SecureCookie {
		t.Fatal("开发环境走 http，不带 Secure")
	}
}

// asynq 与业务客户端同源解析：URL 里的用户名、口令、库号都要带上。
func TestAsynqRedisKeepsCredentials(t *testing.T) {
	cfg := &config.Config{Redis: config.Redis{URL: "redis://worker:pw@127.0.0.1:6380/3"}}
	opt, err := asynqRedis(cfg)
	if err != nil {
		t.Fatal(err)
	}
	o := opt.(asynq.RedisClientOpt)
	if o.Username != "worker" || o.Password != "pw" || o.DB != 3 || o.Addr != "127.0.0.1:6380" {
		t.Fatalf("%+v", o)
	}
}

func TestEngineMethodNotAllowedAndNoTrailingSlashRedirect(t *testing.T) {
	r := &runtime{cfg: testConfig(t), log: zap.NewNop()}
	e := newEngine(r, config.HTTPServer{MaxConcurrency: 8, RequestTimeout: time.Second}, func(c *gin.Context) { c.Next() })

	type responseBody struct {
		Status string `json:"status"`
		Error  struct {
			Code string `json:"code"`
		} `json:"error"`
	}

	// 1. GET /healthz → 200，正文 JSON 解出来 status == "ok"
	{
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("GET /healthz code = %d, want 200", w.Code)
		}
		var body responseBody
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if body.Status != "ok" {
			t.Fatalf("GET /healthz status = %q, want \"ok\"", body.Status)
		}
	}

	// 2. POST /healthz → 405，Allow 头等于 "GET"，正文 JSON 的 error.code == "method_not_allowed"，Content-Type 以 application/json 开头
	{
		req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)

		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST /healthz code = %d, want 405", w.Code)
		}
		if allow := w.Header().Get("Allow"); allow != "GET" {
			t.Fatalf("POST /healthz Allow = %q, want \"GET\"", allow)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("POST /healthz Content-Type = %q, want prefix \"application/json\"", ct)
		}
		var body responseBody
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if body.Error.Code != "method_not_allowed" {
			t.Fatalf("POST /healthz error.code = %q, want \"method_not_allowed\"", body.Error.Code)
		}
	}

	// 3. GET /healthz/ → 404（不是 301/307），error.code == "not_found"，且没有 Location 头
	{
		req := httptest.NewRequest(http.MethodGet, "/healthz/", nil)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)

		if w.Code != http.StatusNotFound {
			t.Fatalf("GET /healthz/ code = %d, want 404", w.Code)
		}
		if loc := w.Header().Get("Location"); loc != "" {
			t.Fatalf("GET /healthz/ Location = %q, want empty", loc)
		}
		var body responseBody
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if body.Error.Code != "not_found" {
			t.Fatalf("GET /healthz/ error.code = %q, want \"not_found\"", body.Error.Code)
		}
	}
}

// 用户端、后台监听上每条连接的发送缓冲不随内核自动调大。12-12 节点轮次第 3 步 36 台同时下载节点端，
// 面板机的 tcp_wmem 上限是 128MB，nginx 读得比 serve 写得慢，serve 的 TCP 套接字内存涨到 320MB，
// 连同进程本身超过单元 512M 被 OOM 杀掉。这里让客户端慢读、服务端一次写 64MB，缓冲不能涨过上限。
func TestHTTPListenerCapsSendBuffer(t *testing.T) {
	ln, err := listenHTTP(context.Background(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cl, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	sv, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer sv.Close()
	go func() {
		buf := make([]byte, 16<<10)
		for {
			if _, err := io.ReadFull(cl, buf); err != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	go func() { _, _ = sv.Write(make([]byte, 64<<20)) }()
	time.Sleep(1500 * time.Millisecond)

	raw, err := sv.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var sndbuf int
	var serr error
	if err := raw.Control(func(fd uintptr) {
		sndbuf, serr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF)
	}); err != nil {
		t.Fatal(err)
	}
	if serr != nil {
		t.Fatal(serr)
	}
	// 内核把设的值记成两倍（含簿记开销）
	if sndbuf > 2*httpSendBuffer {
		t.Fatalf("连接的发送缓冲涨到了 %d KiB，上限应是 %d KiB", sndbuf>>10, 2*httpSendBuffer>>10)
	}
}

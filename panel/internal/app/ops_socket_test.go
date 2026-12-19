package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// 本机运维套接字不登录，所以上面能调什么就是全部的权限：恰好这几条，多一条少一条都红。
// 要加路由先想清楚「root 与面板账号不登录就能做」对不对，再改这张表。
func TestOpsEngineRoutes(t *testing.T) {
	cfg := testConfig(t)
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = rdb.Close() })
	r := &runtime{cfg: cfg, log: zap.NewNop(), redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	_, _, opsEng := newEngines(r, svc, realtime.NewHub(nil, nil, 100), metrics.NewHTTP(prometheus.NewRegistry()))

	var got []string
	for _, ri := range opsEng.Routes() {
		got = append(got, ri.Method+" "+ri.Path)
	}
	sort.Strings(got)
	want := []string{
		"DELETE /v1/servers/rollout/excluded/:id", "GET /v1/servers", "GET /v1/servers/rollout", "PATCH /v1/servers/rollout",
		"POST /v1/servers/revert", "POST /v1/servers/upgrade", "POST /v1/servers/withdraw", "PUT /v1/servers/rollout/excluded/:id",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("本机运维套接字上的路由不对：\n有 %v\n应 %v", got, want)
	}
}

// serveOnSocket 在临时目录里的套接字上跑 h，返回套接字路径。
func serveOnSocket(t *testing.T, h http.Handler) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "ops.sock")
	ln, err := listenOpsSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

// 来源地址恒为空：gin 对 unix 套接字上的请求一律信任转发头，不清空的话本机进程带个 X-Forwarded-For
// 就能让审计记成「某个 IP 的匿名访客」而不是系统。请求号照常有。
func TestOpsEngineIgnoresForwardedAddress(t *testing.T) {
	r := &runtime{cfg: testConfig(t), log: zap.NewNop()}
	e := newOpsEngine(r, func(c *gin.Context) { c.Next() })
	var got reqmeta.Meta
	e.GET("/probe", func(c *gin.Context) { got = reqmeta.From(c.Request.Context()) })
	sock := serveOnSocket(t, e)

	client := newFleetClient(sock).http
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://pandora/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got.IP != "" {
		t.Fatalf("来源地址应为空，实际 %q（请求头里的地址被当真了）", got.IP)
	}
	if got.RequestID == "" {
		t.Fatal("请求号没生成")
	}
}

func TestListenOpsSocket(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "ops.sock")

	ln, err := listenOpsSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("套接字文件应是 0600 的套接字，实际 %v", fi.Mode())
	}

	// 还有进程在听：第二个报错，原来的照常能连
	if _, err := listenOpsSocket(sock); err == nil || !strings.Contains(err.Error(), "已有进程在监听") {
		t.Fatalf("已有监听时应拒绝：%v", err)
	}
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("原来的监听被顶掉了：%v", err)
	}
	_ = c.Close()

	// 进程被杀留下的文件：没人在听，删掉重绑
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("没造出残留的套接字文件：%v", err)
	}
	// 连不上但不是「连接被拒」（这里用没有权限造）：分不清有没有人在听，不删、报错。root 不受权限限制，造不出来
	if os.Geteuid() != 0 {
		if err := os.Chmod(sock, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := listenOpsSocket(sock); err == nil || !strings.Contains(err.Error(), "探不出") {
			t.Fatalf("拨号错误不是连接被拒时应拒绝：%v", err)
		}
		if _, err := os.Lstat(sock); err != nil {
			t.Fatalf("分不清时不该删文件：%v", err)
		}
		if err := os.Chmod(sock, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ln2, err := listenOpsSocket(sock)
	if err != nil {
		t.Fatalf("残留的套接字文件应被换掉：%v", err)
	}
	_ = ln2.Close()
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("关掉监听后套接字文件应删掉：%v", err)
	}

	// 路径上是别的文件：不删、报错
	if err := os.WriteFile(sock, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenOpsSocket(sock); err == nil || !strings.Contains(err.Error(), "不是套接字") {
		t.Fatalf("普通文件应拒绝：%v", err)
	}
	if b, err := os.ReadFile(sock); err != nil || string(b) != "keep" {
		t.Fatalf("普通文件被动了：%q %v", b, err)
	}
}

// runFleet 跑一次 pandora fleet，返回标准输出与错误。
func runFleet(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newFleetCmd()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

const fleetServersJSON = `{"servers":[
 {"id":"11111111-1111-4111-8111-111111111111","name":"tokyo\t01","heartbeat_online":true,"agent_version":"v2026.12.1",
  "binary_sha256":"aa11","serving_node_count":3,"active_node_count":4,
  "upgrade":{"available":true,"target_version":"v2026.12.2","reason":null},"last_upgrade":null},
 {"id":"22222222-2222-4222-8222-222222222222","name":"osaka","heartbeat_online":false,"agent_version":null,
  "binary_sha256":null,"serving_node_count":0,"active_node_count":2,
  "upgrade":{"available":false,"target_version":"v2026.12.2","reason":"not_connected"},
  "last_upgrade":{"status":"failed","target_version":"v2026.12.1","reason_code":"verify_failed","updated_at":"2026-12-01T00:00:00Z"}}
],"total":2}`

// 列的顺序与空值的写法是面板机上脚本的契约：改了要同步用它的脚本。
func TestFleetServersOutput(t *testing.T) {
	sock := serveOnSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/servers" {
			t.Errorf("请求不对：%s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, fleetServersJSON)
	}))

	out, err := runFleet(t, "servers", "--socket", sock)
	if err != nil {
		t.Fatal(err)
	}
	want := "11111111-1111-4111-8111-111111111111\ttokyo 01\tonline\tv2026.12.1\t3\t4\tavailable\tv2026.12.2\t-\t-\t-\taa11\n" +
		"22222222-2222-4222-8222-222222222222\tosaka\toffline\t-\t0\t2\tnot_connected\tv2026.12.2\tfailed\tverify_failed\tv2026.12.1\t-\n"
	if out != want {
		t.Fatalf("输出不对：\n有 %q\n应 %q", out, want)
	}

	// --json 原样给出，字段一个不少
	out, err = runFleet(t, "servers", "--socket", sock, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if json.Unmarshal([]byte(out), &a) != nil || json.Unmarshal([]byte(fleetServersJSON), &b) != nil {
		t.Fatalf("--json 的输出不是 JSON：%s", out)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("--json 应原样给出响应：%s", out)
	}
}

func TestFleetServersDeferred(t *testing.T) {
	sock := serveOnSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"servers":[
			{"upgrade":{"available":true,"auto_deferred":true,"target_version":"v2"}},
			{"upgrade":{"available":false,"auto_deferred":true,"reason":"draining","target_version":"v2"}},
			{"upgrade":{"available":false,"reason":"up_to_date","target_version":"v2"}}]}`)
	}))
	out, err := runFleet(t, "servers", "--socket", sock)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err != nil || len(lines) != 3 {
		t.Fatal(out, err)
	}
	for i, want := range []string{"deferred", "draining", "up_to_date"} {
		cols := strings.Split(lines[i], "\t")
		if len(cols) != 12 || cols[6] != want || cols[7] != "v2" {
			t.Fatal(lines[i])
		}
	}
}

func TestFleetUpgradeAndRevert(t *testing.T) {
	type call struct {
		path string
		body map[string]any
	}
	var calls []call
	sock := serveOnSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求体不是 JSON：%v", err)
		}
		calls = append(calls, call{r.Method + " " + r.URL.Path, body})
		target := "v2026.12.2"
		if strings.HasSuffix(r.URL.Path, "/revert") {
			target = ""
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"target_version": target, "results": []map[string]any{
			{"server_id": "11111111-1111-4111-8111-111111111111", "ok": true, "reason": nil},
			{"server_id": "22222222-2222-4222-8222-222222222222", "ok": false, "reason": "in_progress"},
			{"server_id": "33333333-3333-4333-8333-333333333333", "ok": false, "reason": nil},
		}})
	}))
	ids := []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"}

	out, err := runFleet(t, append([]string{"upgrade", "--socket", sock}, ids...)...)
	if err != nil {
		t.Fatal(err)
	}
	// 没下发又没给原因的不能写成空值 -：脚本会把它当成没事
	want := ids[0] + "\tsent\tv2026.12.2\n" + ids[1] + "\tin_progress\tv2026.12.2\n" + ids[2] + "\tunknown\tv2026.12.2\n"
	if out != want {
		t.Fatalf("upgrade 输出不对：\n有 %q\n应 %q", out, want)
	}
	// 没给机器时请求体里不能有 instance_ids：显式的空名单面板会拒，null 则是「整台服务器」
	if c := calls[0]; c.path != "POST /v1/servers/upgrade" || len(c.body["server_ids"].([]any)) != 3 {
		t.Fatalf("upgrade 请求不对：%+v", c)
	} else if _, has := c.body["instance_ids"]; has {
		t.Fatalf("没给 --instance 时不该带 instance_ids：%+v", c.body)
	}

	out, err = runFleet(t, "revert", "--socket", sock, ids[0], "--instance", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "--instance", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, ids[0]+"\tsent\t-\n") {
		t.Fatalf("revert 输出不对：%q", out)
	}
	if c := calls[1]; c.path != "POST /v1/servers/revert" || len(c.body["instance_ids"].([]any)) != 2 {
		t.Fatalf("revert 请求不对：%+v", c)
	}

	if _, err := runFleet(t, "upgrade", "--socket", sock); err == nil {
		t.Fatal("一台服务器都没给应报错")
	}
}

// 退出码是脚本的契约：面板拒绝是 1，连不上套接字（面板没在跑或正在重启）是 4。
func TestFleetExitCodes(t *testing.T) {
	sock := serveOnSocket(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"conflict","message":"现在不能在线升级：发布包里没有节点端","retryable":false}}`)
	}))
	out, err := runFleet(t, "upgrade", "--socket", sock, "11111111-1111-4111-8111-111111111111")
	if err == nil || exitCode(err) != 1 || out != "" {
		t.Fatalf("面板拒绝应退出 1、不打结果：out=%q err=%v", out, err)
	}
	if !strings.Contains(err.Error(), "409 conflict") || !strings.Contains(err.Error(), "现在不能在线升级") {
		t.Fatalf("错误里应带状态码、错误码与面板的话：%v", err)
	}

	_, err = runFleet(t, "servers", "--socket", filepath.Join(t.TempDir(), "absent.sock"))
	if err == nil || exitCode(err) != exitFleetUnreachable {
		t.Fatalf("连不上套接字应退出 %d：%v（退出码 %d）", exitFleetUnreachable, err, exitCode(err))
	}
}

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// isPing 认出 webhook 体检的 ping，收告警的测试服务器跳过它
func isPing(body []byte) bool {
	var p struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal(body, &p) == nil && p.Kind == "ping"
}

// webhook 体检：两个入口各用自己的密钥、自己的请求头签名，正文 source 不同；交升级入口回 404 连续两次才判异常，
// 告警里不带地址；恢复后记恢复
func TestHookPingSignedAndFlipsAfterTwo(t *testing.T) {
	const alertSecret, handoffSecret = "alerts-secret-fixture", "handoff-secret-fixture"
	var mu sync.Mutex
	var gotAlerts []Alert
	var gotPings []hookPing
	alertHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Watch-Signature") != sign(alertSecret, body) {
			t.Errorf("alerts webhook: bad X-Watch-Signature")
		}
		if r.Header.Get("X-Release-Signature") != "" {
			t.Errorf("alerts webhook must not carry the handoff signature")
		}
		mu.Lock()
		defer mu.Unlock()
		if isPing(body) {
			var p hookPing
			_ = json.Unmarshal(body, &p)
			if p.Source != "pandora-watch" || p.Version != 1 || r.Header.Get("Idempotency-Key") != p.ID ||
				r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("alerts ping: %s %v", body, r.Header)
			}
			gotPings = append(gotPings, p)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var a Alert
		if err := json.Unmarshal(body, &a); err != nil {
			t.Errorf("alert: %s", body)
		}
		gotAlerts = append(gotAlerts, a)
	}))
	defer alertHook.Close()
	handoffDown := true
	var gotHandoff int
	handoff := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p hookPing
		if err := json.Unmarshal(body, &p); err != nil || p.Kind != "ping" || p.Source != "pandora-release" || p.Version != 1 ||
			!regexp.MustCompile(`^watch-ping-\d+-[0-9a-f]{12}$`).MatchString(p.ID) || r.Header.Get("Idempotency-Key") != p.ID {
			t.Errorf("handoff ping: %s", body)
		}
		if r.Header.Get("X-Release-Signature") != sign(handoffSecret, body) || r.Header.Get("X-Watch-Signature") != "" {
			t.Errorf("handoff ping: bad signature headers %v", r.Header)
		}
		mu.Lock()
		defer mu.Unlock()
		gotHandoff++
		if handoffDown {
			http.NotFound(w, r)
		}
	}))
	defer handoff.Close()
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ctl.Close()
	cfg := &Config{ControlURL: ctl.URL, WebhookURL: alertHook.URL, WebhookSecret: alertSecret,
		HandoffURL: handoff.URL, HandoffSecret: handoffSecret, DataDir: t.TempDir()}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	m, err := newMonitor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	m.p.now = m.now
	// 测试服务器的处理在别的 goroutine：每轮 tick 后在锁里取一份快照再看
	var alerts []Alert
	var pings, handoffPings int
	tick := func() {
		m.tick(context.Background())
		mu.Lock()
		alerts, pings, handoffPings = slices.Clone(gotAlerts), len(gotPings), gotHandoff
		mu.Unlock()
	}

	tick()
	if cs := m.st.Checks["hook:handoff"]; cs == nil || cs.State == stateDown || len(alerts) != 0 {
		t.Fatalf("one 404 must not flip: %+v %+v", cs, alerts)
	}
	if cs := m.st.Checks["hook:alerts"]; cs == nil || cs.State != stateOK || pings != 1 {
		t.Fatalf("alerts hook: %+v pings %d", cs, pings)
	}
	// 失败后 5 分钟重试；成功的告警入口 30 分钟内不再 ping
	now = now.Add(5 * time.Minute)
	tick()
	if handoffPings != 2 || pings != 1 {
		t.Fatalf("cadence: handoff pinged %d, alerts pinged %d", handoffPings, pings)
	}
	cs := m.st.Checks["hook:handoff"]
	if cs == nil || cs.State != stateDown || cs.Kind != "hook" || cs.Name != "交升级入口" {
		t.Fatalf("second 404 must flip to down: %+v", cs)
	}
	if len(alerts) != 1 || len(alerts[0].Changes) != 1 || alerts[0].Changes[0].Check != "hook:handoff" {
		t.Fatalf("flip must be pushed: %+v", alerts)
	}
	msg := alerts[0].Changes[0].Message
	if !strings.Contains(msg, "404") || !strings.Contains(msg, "归档") || strings.Contains(msg, handoff.URL) {
		t.Fatalf("message: %q", msg)
	}
	mu.Lock()
	handoffDown = false
	mu.Unlock()
	now = now.Add(5 * time.Minute)
	tick()
	if cs := m.st.Checks["hook:handoff"]; cs.State != stateOK || len(alerts) != 2 || alerts[1].Changes[0].State != stateOK {
		t.Fatalf("recovery: %+v %+v", cs, alerts)
	}

	// 去掉交升级入口后重启：它的检查从状态里删掉，告警入口留着
	if err := m.st.save(); err != nil {
		t.Fatal(err)
	}
	cfg2 := *cfg
	cfg2.HandoffURL, cfg2.HandoffSecret = "", ""
	m2, err := newMonitor(&cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if m2.st.Checks["hook:handoff"] != nil || m2.st.Checks["hook:alerts"] == nil {
		t.Fatalf("retain after removing handoff: %+v", m2.st.Checks)
	}
}

func TestHandoffConfigNeedsBoth(t *testing.T) {
	for _, c := range []*Config{{HandoffURL: "https://hook.example.test/x"}, {HandoffSecret: "s"}, {HandoffURL: "ftp://x", HandoffSecret: "s"}} {
		if c.validate() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	c := &Config{HandoffURL: "https://hook.example.test/abcdefgh", HandoffSecret: "handoff-secret-fixture"}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	secrets := strings.Join(c.secrets(), "\n")
	if !strings.Contains(secrets, c.HandoffURL) || !strings.Contains(secrets, c.HandoffSecret) {
		t.Fatal("handoff url and secret must be scrubbed")
	}
	if quietInMaint["hook"] {
		t.Fatal("hook checks must not be quiet in maint")
	}
}

// 发版兜底的时钟：每 30 分钟在 main 上各触发一次 auto-release.yml、release-watch.yml，带 token；
// GitHub 回 403 连续两次才判异常、推告警，告警里不带 token；没配 token 不触发
func TestDispatchTriggersBothWorkflows(t *testing.T) {
	const token = "github_pat_dispatch_fixture_0123456789"
	var mu sync.Mutex
	var got []string
	deny := false
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet { // 发版结论的读取，不归这里管
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+token || string(body) != `{"ref":"main"}` {
			t.Errorf("bad dispatch: %s %s %q", r.Method, r.URL.Path, body)
		}
		got = append(got, r.URL.Path)
		if deny {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer gh.Close()
	var alerts []Alert
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isPing(body) {
			return
		}
		var a Alert
		_ = json.Unmarshal(body, &a)
		mu.Lock()
		alerts = append(alerts, a)
		mu.Unlock()
	}))
	defer hook.Close()
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ctl.Close()
	cfg := &Config{ControlURL: ctl.URL, GitHubAPI: gh.URL, ReleaseRepo: "o/r", DispatchToken: token,
		WebhookURL: hook.URL, WebhookSecret: "s", DataDir: t.TempDir()}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	m, err := newMonitor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	m.p.now = m.now
	dispatches := func() []string {
		mu.Lock()
		defer mu.Unlock()
		var out []string
		for _, p := range got {
			if strings.HasSuffix(p, "/dispatches") {
				out = append(out, p)
			}
		}
		return out
	}
	want := []string{"/repos/o/r/actions/workflows/auto-release.yml/dispatches", "/repos/o/r/actions/workflows/release-watch.yml/dispatches"}
	m.tick(context.Background())
	if d := dispatches(); !slices.Equal(d, want) {
		t.Fatalf("first tick dispatched %v", d)
	}
	now = now.Add(29 * time.Minute)
	m.tick(context.Background())
	if d := dispatches(); len(d) != 2 {
		t.Fatalf("dispatched again before 30 minutes: %v", d)
	}
	now = now.Add(time.Minute)
	m.tick(context.Background())
	if d := dispatches(); len(d) != 4 {
		t.Fatalf("not dispatched after 30 minutes: %v", d)
	}
	mu.Lock()
	deny = true
	mu.Unlock()
	for i := 0; i < 2; i++ {
		now = now.Add(30 * time.Minute)
		m.tick(context.Background())
	}
	cs := m.st.Checks["dispatch"]
	if cs == nil || cs.State != stateDown {
		t.Fatalf("two 403s must flip to down: %+v", cs)
	}
	mu.Lock()
	defer mu.Unlock()
	var msg string
	for _, a := range alerts {
		for _, c := range a.Changes {
			if c.Check == "dispatch" {
				msg = c.Message
			}
		}
	}
	if !strings.Contains(msg, "403") || strings.Contains(msg, token) {
		t.Fatalf("dispatch alert message: %q", msg)
	}
	if (&Config{DispatchToken: token}).validate() == nil {
		t.Fatal("token without repo accepted")
	}
}

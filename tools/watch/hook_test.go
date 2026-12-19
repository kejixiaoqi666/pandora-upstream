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

// 值班入口连续两次 ping 回 404 才判异常，告警里不带地址；恢复后记恢复。
func TestHookPingSignedAndFlipsAfterTwo(t *testing.T) {
	const alertSecret = "alerts-secret-fixture"
	if quietInMaint["hook"] {
		t.Fatal("hook checks must not be quiet in maint")
	}
	var mu sync.Mutex
	var gotAlerts []Alert
	var gotPings []hookPing
	alertHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Watch-Signature") != sign(alertSecret, body) {
			t.Errorf("alerts webhook: bad X-Watch-Signature")
		}
		mu.Lock()
		defer mu.Unlock()
		if isPing(body) {
			var p hookPing
			_ = json.Unmarshal(body, &p)
			if p.Source != "pandora-watch" || p.Version != 1 || r.Header.Get("Idempotency-Key") != p.ID ||
				!regexp.MustCompile(`^watch-ping-\d+-[0-9a-f]{12}$`).MatchString(p.ID) || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("alerts ping: %s %v", body, r.Header)
			}
			gotPings = append(gotPings, p)
			if len(gotPings) <= 2 {
				http.NotFound(w, r)
				return
			}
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
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ctl.Close()
	cfg := &Config{ControlURL: ctl.URL, WebhookURL: alertHook.URL, WebhookSecret: alertSecret, DataDir: t.TempDir()}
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
	var pings int
	tick := func() {
		m.tick(context.Background())
		mu.Lock()
		alerts, pings = slices.Clone(gotAlerts), len(gotPings)
		mu.Unlock()
	}

	tick()
	if cs := m.st.Checks["hook:alerts"]; cs == nil || cs.State == stateDown || len(alerts) != 0 || pings != 1 {
		t.Fatalf("one 404 must not flip: %+v %+v", cs, alerts)
	}
	now = now.Add(5 * time.Minute)
	tick()
	cs := m.st.Checks["hook:alerts"]
	if cs == nil || cs.State != stateDown || cs.Kind != "hook" || cs.Name != "值班告警入口" || pings != 2 {
		t.Fatalf("second 404 must flip to down: %+v", cs)
	}
	if len(alerts) != 1 || len(alerts[0].Changes) != 1 || alerts[0].Changes[0].Check != "hook:alerts" {
		t.Fatalf("flip must be pushed: %+v", alerts)
	}
	msg := alerts[0].Changes[0].Message
	if !strings.Contains(msg, "404") || !strings.Contains(msg, "归档") || strings.Contains(msg, alertHook.URL) {
		t.Fatalf("message: %q", msg)
	}
	now = now.Add(5 * time.Minute)
	tick()
	if cs := m.st.Checks["hook:alerts"]; cs.State != stateOK || len(alerts) != 2 || alerts[1].Changes[0].State != stateOK {
		t.Fatalf("recovery: %+v %+v", cs, alerts)
	}
	now = now.Add(29 * time.Minute)
	tick()
	if pings != 3 {
		t.Fatalf("early retry after recovery: %d", pings)
	}
	now = now.Add(time.Minute)
	tick()
	if pings != 4 {
		t.Fatalf("missing scheduled ping: %d", pings)
	}
}

// 主入口与备用入口互相看护：主入口不通的翻转只推备用入口（推主入口它也收不到），备用入口不通的翻转与别的告警只推主入口；
// 两个入口用同一把签名密钥。备用入口必须和主入口一起配。
func TestHooksWatchEachOther(t *testing.T) {
	const secret = "alerts-secret-fixture"
	type hookSrv struct {
		srv    *httptest.Server
		mu     sync.Mutex
		down   bool
		checks []string // 收到的告警里的 check，按收到的先后
	}
	newHook := func() *hookSrv {
		h := &hookSrv{}
		h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get("X-Watch-Signature") != sign(secret, body) {
				t.Errorf("bad X-Watch-Signature")
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.down {
				http.NotFound(w, r)
				return
			}
			if isPing(body) {
				return
			}
			var a Alert
			_ = json.Unmarshal(body, &a)
			for _, c := range a.Changes {
				h.checks = append(h.checks, c.Check+" "+c.State)
			}
		}))
		return h
	}
	got := func(h *hookSrv) []string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.checks)
	}
	setDown := func(h *hookSrv, v bool) {
		h.mu.Lock()
		h.down = v
		h.mu.Unlock()
	}
	main, fb := newHook(), newHook()
	defer main.srv.Close()
	defer fb.srv.Close()
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ctl.Close()
	if (&Config{FallbackURL: fb.srv.URL}).validate() == nil {
		t.Fatal("fallback without the main webhook accepted")
	}
	cfg := &Config{ControlURL: ctl.URL, WebhookURL: main.srv.URL, FallbackURL: fb.srv.URL, WebhookSecret: secret, DataDir: t.TempDir()}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	m, err := newMonitor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	m.p.now = m.now
	m.tick(context.Background())
	if m.st.Checks[alertHookKey] == nil || m.st.Checks[fallbackHookKey] == nil {
		t.Fatalf("both entries must be pinged: %+v", m.st.Checks)
	}

	// 主入口宿主被归档：两次 404 后翻转只到备用入口
	setDown(main, true)
	for range 2 {
		now = now.Add(30 * time.Minute)
		m.tick(context.Background())
	}
	if g := got(fb); !slices.Equal(g, []string{"hook:alerts down"}) {
		t.Fatalf("fallback must get the main entry's flip: %v", g)
	}
	// 主入口恢复：恢复同样只到备用入口，主入口这边什么都没收到
	setDown(main, false)
	now = now.Add(5 * time.Minute)
	m.tick(context.Background())
	if g := got(fb); !slices.Equal(g, []string{"hook:alerts down", "hook:alerts ok"}) || len(got(main)) != 0 {
		t.Fatalf("main recovery: fallback %v main %v", g, got(main))
	}

	// 备用入口宿主被归档：翻转推主入口；别的告警也只推主入口
	setDown(fb, true)
	for range 2 {
		now = now.Add(30 * time.Minute)
		m.tick(context.Background())
	}
	if g := got(main); !slices.Equal(g, []string{"hook:fallback down"}) {
		t.Fatalf("main must get the fallback entry's flip: %v", g)
	}
	m.record(context.Background(), []result{{Key: "http:user", Kind: "http", Name: "用户端", State: stateDown, Need: 1}})
	if g := got(main); !slices.Equal(g, []string{"hook:fallback down", "http:user down"}) || len(got(fb)) != 2 {
		t.Fatalf("other alerts go to the main entry only: main %v fallback %v", g, got(fb))
	}
	if len(m.st.Outbox) != 0 {
		t.Fatalf("nothing should be left undelivered: %+v", m.st.Outbox)
	}
	// 同一轮里备用入口与页面一起翻转：分成两条，插件才能对入口那条只 notify_user
	s := &store{Checks: map[string]*checkState{}}
	m.n.queue(s, now, []change{{Check: fallbackHookKey, Kind: "hook", State: stateOK}, {Check: "http:user", Kind: "http", State: stateOK}})
	if len(s.Outbox) != 2 || len(s.Outbox[0].Alert.Changes) != 1 || len(s.Outbox[1].Alert.Changes) != 1 || s.Outbox[1].Alert.Changes[0].Kind != "hook" {
		t.Fatalf("hook flips must be their own alert: %+v", s.Outbox)
	}
}

func TestSnapshotDropsRetiredHooks(t *testing.T) {
	cfg := &Config{WebhookURL: "https://hook.example.test/alerts", DataDir: t.TempDir()}
	s := loadStore(cfg.DataDir)
	for _, key := range []string{"hook:alerts", "hook:old"} {
		s.Checks[key] = &checkState{Kind: "hook", State: stateDown}
		s.Events = append(s.Events, change{Kind: "hook", Check: key, State: stateDown})
	}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	m, err := newMonitor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	doc := m.snapshot()
	if doc.Down != 1 || len(doc.Checks) != 1 || doc.Checks[0].Key != "hook:alerts" || len(doc.Events) != 1 || doc.Events[0].Check != "hook:alerts" {
		t.Fatalf("unexpected snapshot: %+v", doc)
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

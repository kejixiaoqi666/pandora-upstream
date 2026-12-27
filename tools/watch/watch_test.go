package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestApplyThresholdAndRecovery(t *testing.T) {
	s := &store{Checks: map[string]*checkState{}}
	t0 := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	down := func(msg string) []result {
		return []result{{Key: "http:a", Kind: "http", Name: "a", State: stateDown, Message: msg, Need: 2}}
	}
	ok := []result{{Key: "http:a", Kind: "http", Name: "a", State: stateOK, Need: 2}}

	if cs := s.apply(t0, ok); len(cs) != 0 {
		t.Fatalf("unknown → ok must not notify: %+v", cs)
	}
	if cs := s.apply(t0.Add(time.Minute), down("502")); len(cs) != 0 {
		t.Fatalf("one failure below Need=2 must not notify: %+v", cs)
	}
	// 一次成功清零连续失败数：之后再失败一次仍不够
	s.apply(t0.Add(2*time.Minute), ok)
	if cs := s.apply(t0.Add(3*time.Minute), down("502")); len(cs) != 0 {
		t.Fatalf("failure count was not reset by a success: %+v", cs)
	}
	cs := s.apply(t0.Add(4*time.Minute), down("503"))
	if len(cs) != 1 || cs[0].State != stateDown || cs[0].Previous != stateOK || cs[0].Message != "503" {
		t.Fatalf("second consecutive failure must flip to down once: %+v", cs)
	}
	if cs := s.apply(t0.Add(5*time.Minute), down("504")); len(cs) != 0 {
		t.Fatalf("staying down must not notify again: %+v", cs)
	}
	if got := s.Checks["http:a"]; got.Message != "504" || got.Since != t0.Add(4*time.Minute) {
		t.Fatalf("down keeps its start time and shows the latest message: %+v", got)
	}
	cs = s.apply(t0.Add(6*time.Minute), ok)
	if len(cs) != 1 || cs[0].State != stateOK || cs[0].Previous != stateDown {
		t.Fatalf("down → ok must notify recovery: %+v", cs)
	}
	if n := len(s.Checks["http:a"].Failures); n != 4 {
		t.Fatalf("24h failure count = %d, want 4", n)
	}
	// unknown 不计失败、不翻转
	s.apply(t0.Add(7*time.Minute), []result{{Key: "hb", Kind: "heartbeat", State: stateUnknown, Message: "还没收到"}})
	if hb := s.Checks["hb"]; hb.State != stateUnknown || hb.Fails != 0 {
		t.Fatalf("unknown result changed state: %+v", hb)
	}
}

func TestRetainDropsRemovedNodesSilently(t *testing.T) {
	s := &store{Checks: map[string]*checkState{}}
	now := time.Now()
	s.apply(now, []result{
		{Key: "node:a", Kind: "node", State: stateDown, Need: 1},
		{Key: "node:b", Kind: "node", State: stateOK},
		{Key: "http:x", Kind: "http", State: stateOK},
	})
	s.retain(map[string]bool{"node:b": true}, "node")
	if _, ok := s.Checks["node:a"]; ok {
		t.Fatal("removed node still tracked")
	}
	if s.Checks["node:b"] == nil || s.Checks["http:x"] == nil {
		t.Fatal("retain removed checks it should keep")
	}
}

func TestRealProxiesSkipsOnlyInfoNodes(t *testing.T) {
	body := []byte(`proxies:
  - {name: "剩余流量：10 GB", type: ss, server: 127.0.0.1, port: 1, cipher: aes-128-gcm, password: x}
  - {name: "本机中转", type: ss, server: 127.0.0.1, port: 8388, cipher: aes-128-gcm, password: x}
  - {name: "香港 01", type: vless, server: hk.example.test, port: 443, uuid: 00000000-0000-0000-0000-000000000000}
  - {type: ss, server: a.example.test, port: 1}
`)
	got, err := realProxies(body)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range got {
		names = append(names, p["name"].(string))
	}
	if strings.Join(names, ",") != "本机中转,香港 01" {
		t.Fatalf("real proxies = %v", names)
	}
	if _, err := realProxies([]byte("<html>")); err == nil {
		t.Fatal("HTML accepted as a subscription")
	}
}

func TestSubURLFromProbeLinkAndScrub(t *testing.T) {
	tok := "AbCdEfGhIjKlMnOpQrSt"
	c := &Config{OpsToken: strings.Repeat("o", 32), ProbeSubURL: "https://panel.example.test/0123456789ab/" + tok}
	c.Subscriptions = []SubTarget{{Name: "主域名"}, {Name: "订阅域名 A", Host: "sub-a.example.test"}}
	c.NodeSubscription = "主域名"
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if c.Subscriptions[1].URL != "https://sub-a.example.test/0123456789ab/"+tok {
		t.Fatalf("host not swapped: %s", c.Subscriptions[1].URL)
	}
	// 拉订阅出错时，url.Error 里的完整链接不能进告警
	err := &url.Error{Op: "Get", URL: c.Subscriptions[1].URL, Err: errors.New("connection reset by peer")}
	if msg := errText(err); strings.Contains(msg, tok) {
		t.Fatalf("errText leaked the token: %s", msg)
	}
	var pairs []string
	for _, s := range c.secrets() {
		if len(s) >= 8 {
			pairs = append(pairs, s, "[已抹掉]")
		}
	}
	if msg := strings.NewReplacer(pairs...).Replace("令牌 " + tok + " 出现了"); strings.Contains(msg, tok) {
		t.Fatalf("scrub missed the bare token: %s", msg)
	}
	c2 := &Config{}
	c2.Subscriptions = []SubTarget{{Name: "x"}}
	if c2.validate() == nil {
		t.Fatal("subscription without url and without WATCH_PROBE_SUB_URL accepted")
	}
}

func TestHeartbeatRelayAndCheck(t *testing.T) {
	token := strings.Repeat("h", 40)
	dir := t.TempDir()
	hb := newHBServer(token, "", dir)
	t0 := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	hb.now = func() time.Time { return t0 }
	srv := httptest.NewServer(hb)
	defer srv.Close()

	post := func(path, body string) int {
		resp, err := http.Post(srv.URL+path, "application/x-www-form-urlencoded", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := post("/hb/"+strings.Repeat("x", 40), "status=ok&problems=0"); c != 404 {
		t.Fatalf("wrong token got %d", c)
	}
	if c := post("/hb/"+token, "status=broken&problems=0"); c != 400 {
		t.Fatalf("bad status got %d", c)
	}

	now := t0
	p := &prober{cfg: &Config{HeartbeatBase: srv.URL, HeartbeatToken: token}, client: newHTTPClient(), now: func() time.Time { return now }}
	ctx := context.Background()
	if r, _ := p.heartbeatCheck(ctx); r.State != stateUnknown {
		t.Fatalf("no record must be unknown: %+v", r)
	}
	if c := post("/hb/"+token, "status=alert&problems=3"); c != 204 {
		t.Fatalf("heartbeat got %d", c)
	}
	if r, _ := p.heartbeatCheck(ctx); r.State != stateDown || !strings.Contains(r.Message, "3 个问题") {
		t.Fatalf("alert heartbeat: %+v", r)
	}
	post("/hb/"+token, "status=ok&problems=0")
	now = t0.Add(24 * time.Minute)
	if r, _ := p.heartbeatCheck(ctx); r.State != stateOK {
		t.Fatalf("24 min old heartbeat must still be ok: %+v", r)
	}
	now = t0.Add(26 * time.Minute)
	if r, _ := p.heartbeatCheck(ctx); r.State != stateDown || !strings.Contains(r.Message, "26 分钟") {
		t.Fatalf("26 min old heartbeat must be down: %+v", r)
	}
	// 重启后读回最后一次
	if got := newHBServer(token, "", dir).last; got.Status != "ok" || !got.ReceivedAt.Equal(t0) {
		t.Fatalf("heartbeat not persisted: %+v", got)
	}
	// 接收端读不到：连续 3 次才报
	p.cfg.HeartbeatBase = "http://127.0.0.1:1"
	if r, _ := p.heartbeatCheck(ctx); r.State != stateDown || r.Need != 3 {
		t.Fatalf("unreachable relay: %+v", r)
	}
}

func TestNodesNeverOKStayQuiet(t *testing.T) {
	s := &store{Checks: map[string]*checkState{}}
	t0 := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	node := func(key, state string) result {
		return result{Key: key, Kind: "node", Name: key, State: state, Need: 2, QuietUntilOK: true}
	}
	// 从探测站本来就连不到：一直失败，变 down 但不推送；状态页照样是 down
	for i := 0; i < 3; i++ {
		if cs := s.apply(t0.Add(time.Duration(i)*time.Minute), []result{node("node:iepl", stateDown)}); len(cs) != 0 {
			t.Fatalf("never-ok node notified: %+v", cs)
		}
	}
	if s.Checks["node:iepl"].State != stateDown {
		t.Fatalf("never-ok node not shown as down: %+v", s.Checks["node:iepl"])
	}
	// 后来通了：没报过异常，恢复也不报
	if cs := s.apply(t0.Add(5*time.Minute), []result{node("node:iepl", stateOK)}); len(cs) != 0 {
		t.Fatalf("recovery of a never-alerted node notified: %+v", cs)
	}
	// 通过一次以后再坏：照常报，恢复也报
	s.apply(t0.Add(6*time.Minute), []result{node("node:iepl", stateDown)})
	cs := s.apply(t0.Add(7*time.Minute), []result{node("node:iepl", stateDown)})
	if len(cs) != 1 || cs[0].State != stateDown {
		t.Fatalf("node that was ok and broke must notify: %+v", cs)
	}
	if cs := s.apply(t0.Add(8*time.Minute), []result{node("node:iepl", stateOK)}); len(cs) != 1 || cs[0].State != stateOK {
		t.Fatalf("recovery after an alert must notify: %+v", cs)
	}
	// 页面没有 QuietUntilOK：第一次就坏也报
	s.apply(t0, []result{{Key: "http:a", Kind: "http", State: stateDown, Need: 2}})
	if cs := s.apply(t0.Add(time.Minute), []result{{Key: "http:a", Kind: "http", State: stateDown, Need: 2}}); len(cs) != 1 {
		t.Fatalf("page down from the start must notify: %+v", cs)
	}
}

func TestUnknownAfterOKGoesPending(t *testing.T) {
	s := &store{Checks: map[string]*checkState{}}
	now := time.Now()
	s.apply(now, []result{{Key: "heartbeat", Kind: "heartbeat", State: stateOK}})
	if cs := s.apply(now, []result{{Key: "heartbeat", Kind: "heartbeat", State: stateUnknown}}); len(cs) != 0 || s.Checks["heartbeat"].State != stateUnknown {
		t.Fatalf("ok → unknown: %+v %+v", cs, s.Checks["heartbeat"])
	}
	// 测试那次心跳过期判了异常、接收端记录清掉以后：回到待定，不推送
	s.apply(now, []result{{Key: "heartbeat", Kind: "heartbeat", State: stateDown, Need: 1}})
	if cs := s.apply(now, []result{{Key: "heartbeat", Kind: "heartbeat", State: stateUnknown}}); len(cs) != 0 || s.Checks["heartbeat"].State != stateUnknown {
		t.Fatalf("down → unknown: %+v %+v", cs, s.Checks["heartbeat"])
	}
}

func TestWantNodeAndConfiguredKeys(t *testing.T) {
	c := &Config{}
	c.NodeInclude = []string{"香港", "日本"}
	c.NodeExclude = []string{"IEPL", "IPv6"}
	for name, want := range map[string]bool{"香港 01": true, "日本 IPv6": false, "香港 IEPL 02": false, "美国 01": false} {
		if c.wantNode(name) != want {
			t.Errorf("wantNode(%q) = %v", name, !want)
		}
	}
	c.NodeInclude = nil
	if !c.wantNode("美国 01") || c.wantNode("新加坡 IEPL") {
		t.Error("exclude only")
	}
	c.HTTP = []HTTPTarget{{Name: "首页"}}
	c.Subscriptions = []SubTarget{{Name: "默认组"}}
	s := &store{Checks: map[string]*checkState{}}
	s.apply(time.Now(), []result{
		{Key: "http:首页", Kind: "http", State: stateOK}, {Key: "cert:首页", Kind: "cert", State: stateOK},
		{Key: "http:旧页", Kind: "http", State: stateDown, Need: 1}, {Key: "sub:主域名", Kind: "sub", State: stateDown, Need: 1},
		{Key: "sub:默认组", Kind: "sub", State: stateOK}, {Key: "node:a", Kind: "node", State: stateOK},
	})
	s.retain(c.configuredKeys(), "http", "cert", "sub")
	var got []string
	for k := range s.Checks {
		got = append(got, k)
	}
	slices.Sort(got)
	if strings.Join(got, ",") != "cert:首页,http:首页,node:a,sub:默认组" {
		t.Fatalf("after retain: %v", got)
	}
}

// 变更进行中（心跳带 maint）：页面、心跳等变坏不记不推；形状不对的 maint 整条心跳拒收；心跳过期后不再信 maint。
func TestMaintQuietsFlaps(t *testing.T) {
	token := strings.Repeat("h", 40)
	hb := newHBServer(token, "", t.TempDir())
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	hb.now = func() time.Time { return t0 }
	srv := httptest.NewServer(hb)
	defer srv.Close()
	post := func(body string) int {
		resp, err := http.Post(srv.URL+"/hb/"+token, "application/x-www-form-urlencoded", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := post("status=alert&problems=1&maint=Panel%3Brm"); c != 400 {
		t.Fatalf("bad maint got %d", c)
	}
	if c := post("status=alert&problems=2&maint=panel"); c != 204 {
		t.Fatalf("heartbeat got %d", c)
	}
	now := t0.Add(time.Minute)
	p := &prober{cfg: &Config{HeartbeatBase: srv.URL, HeartbeatToken: token}, client: newHTTPClient(), now: func() time.Time { return now }}
	hr, b := p.heartbeatCheck(context.Background())
	if b.Maint != "panel" || hr.State != stateDown {
		t.Fatalf("beat: %+v %+v", hr, b)
	}

	cfg := &Config{}
	m := &monitor{cfg: cfg, n: &notifier{cfg: cfg}, now: func() time.Time { return now }, scrub: strings.NewReplacer(),
		st: &store{Checks: map[string]*checkState{}, path: t.TempDir() + "/state.json"}, maint: b.Maint, maintAt: b.ReceivedAt}
	page := result{Key: "http:user", Kind: "http", Name: "用户端", State: stateDown, Need: 1}
	hook := result{Key: alertHookKey, Kind: "hook", Name: "值班告警入口", State: stateDown, Need: 1}
	m.record(context.Background(), []result{hr, page, hook})
	if len(m.st.Events) != 1 || m.st.Events[0].Check != alertHookKey {
		t.Fatalf("in maint only checks unrelated to the change may flip: %+v", m.st.Events)
	}
	if m.st.Checks["http:user"] != nil || m.st.Checks["heartbeat"] != nil {
		t.Fatalf("in maint page and heartbeat must not be recorded: %+v", m.st.Checks)
	}
	// 心跳超过 25 分钟没来：maint 不再算数，页面照报
	now = t0.Add(30 * time.Minute)
	m.record(context.Background(), []result{page})
	if cs := m.st.Checks["http:user"]; cs == nil || cs.State != stateDown {
		t.Fatalf("stale maint must not quiet the page: %+v", cs)
	}
}

// 单台节点翻转只上状态页、不推送；同一轮里别的项照推，推出去的告警里也不带节点项
func TestNodeFlipsNotPushed(t *testing.T) {
	cfg := &Config{WebhookURL: "http://127.0.0.1:1/hook"}
	n := &notifier{cfg: cfg}
	s := &store{Checks: map[string]*checkState{}}
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	node := change{Check: "node:jp1", Kind: "node", State: stateDown}
	n.queue(s, now, []change{node})
	if len(s.Outbox) != 0 {
		t.Fatalf("node-only flip must not be pushed: %+v", s.Outbox[0].Alert)
	}
	page := change{Check: "http:user", Kind: "http", State: stateDown}
	n.queue(s, now, []change{node, page})
	if len(s.Outbox) != 1 || len(s.Outbox[0].Alert.Changes) != 1 || s.Outbox[0].Alert.Changes[0].Check != "http:user" {
		t.Fatalf("mixed flip must push only the page: %+v", s.Outbox)
	}
}

// 心跳带报错标签：只把 24 小时内没报过的推给值班 webhook（kind errors，签了名），同一批再来不推，24 小时后再出现又推；
// 两次推送至少隔 30 分钟；形状不对的 errs 整个心跳拒收
func TestHeartbeatErrorsWakeOnlyOnNewLabels(t *testing.T) {
	token := strings.Repeat("e", 40)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	hb := newHBServer(token, "", t.TempDir())
	hb.now = func() time.Time { return now }
	hbs := httptest.NewServer(hb)
	defer hbs.Close()
	post := func(errs string) int {
		resp, err := http.PostForm(hbs.URL+"/hb/"+token, url.Values{"status": {"ok"}, "problems": {"0"}, "errs": {errs}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	l := func(c string) string { return "err-" + strings.Repeat(c, 12) }
	for _, bad := range []string{"err-ABCDEF012345", "err-0123", l("a") + ",x", l("a") + ",", strings.Repeat(l("a")+",", 20) + l("b")} {
		if c := post(bad); c != 400 {
			t.Fatalf("errs %q got %d", bad, c)
		}
	}

	const secret = "webhook-secret-fixture"
	var woke [][]string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Watch-Signature") != sign(secret, body) {
			t.Errorf("unsigned webhook")
		}
		if isPing(body) {
			return
		}
		var a Alert
		if err := json.Unmarshal(body, &a); err != nil || len(a.Changes) != 1 || a.Changes[0].Kind != "errors" || a.Changes[0].State != stateDown {
			t.Errorf("errors alert: %s", body)
		}
		woke = append(woke, strings.Split(a.Changes[0].Message, ","))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ctl.Close()
	cfg := &Config{ControlURL: ctl.URL, HeartbeatBase: hbs.URL, HeartbeatToken: token, WebhookURL: hook.URL, WebhookSecret: secret, DataDir: t.TempDir()}
	m, err := newMonitor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now }
	m.p.now = m.now
	step := func(errs string, want ...string) {
		t.Helper()
		if c := post(errs); c != 204 {
			t.Fatalf("errs %q got %d", errs, c)
		}
		woke = nil
		m.due = map[string]time.Time{}
		m.tick(context.Background())
		var got []string
		for _, w := range woke {
			got = append(got, w...)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("errs %q at %s: woke for %v, want %v", errs, now.Format(time.Kitchen), got, want)
		}
	}
	t0 := now
	step(l("a"), l("a"))
	now = t0.Add(2 * time.Hour)
	step(l("a")+","+l("b"), l("b"))
	step("")
	now = t0.Add(23 * time.Hour)
	step(l("b") + "," + l("a"))
	// a 报过 25 小时了、b 才 23 小时：只有 a 再叫醒一次
	now = t0.Add(25 * time.Hour)
	step(l("b")+","+l("a"), l("a"))
	// 离上次叫醒不到 30 分钟：新冒出的先攒着，到点和后来的一起推，心跳里不再带它们也推
	now = t0.Add(25*time.Hour + 10*time.Minute)
	step(l("c"))
	now = t0.Add(25*time.Hour + 20*time.Minute)
	step(l("c") + "," + l("d"))
	now = t0.Add(25*time.Hour + 31*time.Minute)
	step("", l("c"), l("d"))
	if m.st.Checks["errors"] != nil {
		t.Fatal("errors must not become a check on the status page")
	}
}

// 心跳已经异常时问题集合摘要变了再推一次；同一摘要不重复推，变更进行中不推，恢复后清空；旧版巡检不带摘要照旧只推翻转；
// 形状不对的摘要整条心跳拒收
func TestHeartbeatRepushesWhenProblemsChange(t *testing.T) {
	token := strings.Repeat("d", 40)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	hb := newHBServer(token, "", t.TempDir())
	hb.now = func() time.Time { return now }
	hbs := httptest.NewServer(hb)
	defer hbs.Close()
	post := func(v url.Values) int {
		resp, err := http.PostForm(hbs.URL+"/hb/"+token, v)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, bad := range []string{"ABCDEF012345", "0123", "0123456789abc"} {
		if c := post(url.Values{"status": {"alert"}, "problems": {"1"}, "digest": {bad}}); c != 400 {
			t.Fatalf("digest %q got %d", bad, c)
		}
	}
	var pushed []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isPing(body) {
			return
		}
		var a Alert
		_ = json.Unmarshal(body, &a)
		for _, c := range a.Changes {
			pushed = append(pushed, c.Check+" "+c.Previous+"→"+c.State)
		}
	}))
	defer hook.Close()
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ctl.Close()
	m, err := newMonitor(&Config{ControlURL: ctl.URL, HeartbeatBase: hbs.URL, HeartbeatToken: token, WebhookURL: hook.URL, WebhookSecret: "s", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now }
	m.p.now = m.now
	step := func(v url.Values, want ...string) {
		t.Helper()
		if c := post(v); c != 204 {
			t.Fatalf("heartbeat %v got %d", v, c)
		}
		pushed = nil
		m.due = map[string]time.Time{}
		m.tick(context.Background())
		if !slices.Equal(pushed, want) {
			t.Fatalf("heartbeat %v: pushed %v, want %v", v, pushed, want)
		}
		now = now.Add(10 * time.Minute)
	}
	alert := func(n, digest string) url.Values {
		return url.Values{"status": {"alert"}, "problems": {n}, "digest": {digest}}
	}
	a, b := strings.Repeat("a", 12), strings.Repeat("b", 12)
	step(url.Values{"status": {"ok"}, "problems": {"0"}})
	step(alert("1", a), "heartbeat ok→down")
	step(alert("1", a))
	step(alert("2", b), "heartbeat down→down") // 条数变不变都看摘要：新问题叫醒值班
	step(alert("2", b))
	v := alert("3", a)
	v.Set("maint", "panel")
	step(v)                                    // 变更进行中：心跳异常本来就不记不推
	step(alert("3", a), "heartbeat down→down") // 变更期间冒出、结束后还在的问题，结束后推
	step(url.Values{"status": {"ok"}, "problems": {"0"}}, "heartbeat down→ok")
	if m.st.HbDigest != "" {
		t.Fatalf("recovery must clear the digest: %q", m.st.HbDigest)
	}
	step(url.Values{"status": {"alert"}, "problems": {"1"}}, "heartbeat ok→down")
	step(url.Values{"status": {"alert"}, "problems": {"2"}}) // 旧版巡检不带摘要
}

// 心跳带面板升级结果：每个单元的结果推一次 upgrade 告警，形状不对整个心跳拒收。还没升级的面板机另带的 freeze=
// （冻结 2026-12-19 撤掉）照收、不推
func TestHeartbeatUpgradeWake(t *testing.T) {
	token := strings.Repeat("u", 40)
	hbs := httptest.NewServer(newHBServer(token, "", t.TempDir()))
	defer hbs.Close()
	post := func(upgrade, freeze string) int {
		resp, err := http.PostForm(hbs.URL+"/hb/"+token, url.Values{"status": {"ok"}, "problems": {"0"}, "upgrade": {upgrade}, "freeze": {freeze}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, bad := range [][2]string{{"u1,v1", ""}, {"u1,v1,Rolled", ""}, {"u 1,v1,ok", ""}} {
		if c := post(bad[0], bad[1]); c != 400 {
			t.Fatalf("upgrade %q freeze %q got %d", bad[0], bad[1], c)
		}
	}
	var woke []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isPing(body) {
			return
		}
		var a Alert
		if err := json.Unmarshal(body, &a); err != nil {
			t.Errorf("alert: %s", body)
		}
		for _, c := range a.Changes {
			woke = append(woke, c.Kind+"="+c.Message)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ctl.Close()
	m, err := newMonitor(&Config{ControlURL: ctl.URL, HeartbeatBase: hbs.URL, HeartbeatToken: token, WebhookURL: hook.URL, WebhookSecret: "s", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	step := func(upgrade, freeze string, want ...string) {
		t.Helper()
		if c := post(upgrade, freeze); c != 204 {
			t.Fatalf("upgrade %q freeze %q got %d", upgrade, freeze, c)
		}
		woke = nil
		m.due = map[string]time.Time{}
		m.tick(context.Background())
		if strings.Join(woke, "|") != strings.Join(want, "|") {
			t.Fatalf("upgrade %q freeze %q: woke %v, want %v", upgrade, freeze, woke, want)
		}
	}
	step("", "")
	f1, f2 := "rolled-back,v2026.12.1,20261212T010000Z-11", "rolled-back,v2026.12.1,20261212T030000Z-22"
	step("pandora-upgrade-20261212T010000Z,v2026.12.1,rolled-back", f1,
		"upgrade=pandora-upgrade-20261212T010000Z,v2026.12.1,rolled-back")
	step("pandora-upgrade-20261212T010000Z,v2026.12.1,rolled-back", f1)
	step("pandora-upgrade-20261212T010000Z,v2026.12.1,rolled-back", f2)
	step("pandora-upgrade-20261212T010000Z,v2026.12.1,rolled-back", "")
	step("pandora-upgrade-20261212T020000Z,v2026.12.2,ok", f1,
		"upgrade=pandora-upgrade-20261212T020000Z,v2026.12.2,ok")
	step("pandora-upgrade-20261212T030000Z,v2026.12.3,stuck", "", "release=stuck:v2026.12.3")
	step("pandora-upgrade-20261212T030000Z,v2026.12.3,stuck", "")
	if m.st.RelRun != 0 || m.st.releaseWake(time.Now().Add(31*time.Minute), 1, "stuck:v2026.12.3") != "stuck:v2026.12.3" {
		t.Fatal("首次接手没完成时仍须定时兜底")
	}
	step("pandora-upgrade-20261212T050000Z,v2026.12.3,ok", "", "upgrade=pandora-upgrade-20261212T050000Z,v2026.12.3,ok")
	if m.st.Checks["upgrade"] != nil || m.st.Checks["freeze"] != nil {
		t.Fatal("upgrade and old freeze fields must not become checks on the status page")
	}
}

// 发版兜底：读 release-watch 最近一次成功 run 的「结论」步骤；stuck、unclaimed 一次就叫醒一次，中间隔了 none 重新数；
// stuck 一次就叫；同一个 run 不重复看，同一个结论不重复叫。2026-12-19 之前的 run 里的「核验」步骤不再叫醒（核验登记撤掉）；
// 最近一次成功的 run 超过 2 小时（兜底停了）推 verify-error，同一段停摆一次
func TestReleaseWatchWakes(t *testing.T) {
	var runID int64
	var runAt time.Time
	var verdict, verify string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/actions/workflows/release-watch.yml/runs" && r.URL.Query().Get("status") == "success":
			fmt.Fprintf(w, `{"workflow_runs":[{"id":%d,"created_at":%q}]}`, runID, runAt.Format(time.RFC3339))
		case r.URL.Path == fmt.Sprintf("/repos/o/r/actions/runs/%d/jobs", runID):
			steps := fmt.Sprintf(`{"name":"release.sh plan","conclusion":"success"},{"name":"结论 %s","conclusion":"success"}`, verdict)
			if verify != "" {
				steps += fmt.Sprintf(`,{"name":"核验 %s","conclusion":"success"}`, verify)
			}
			fmt.Fprintf(w, `{"jobs":[{"steps":[%s]}]}`, steps)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	var woke []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isPing(body) {
			return
		}
		var a Alert
		err := json.Unmarshal(body, &a)
		kind := "release"
		if err == nil && len(a.Changes) == 1 && strings.HasPrefix(a.Changes[0].Message, "error") {
			kind = "verify-error"
		}
		if err != nil || len(a.Changes) != 1 || a.Changes[0].Kind != kind {
			t.Errorf("release alert: %+v %v", a, err)
		}
		// verify-error 的消息「error：原因」只比冒号前
		head, _, _ := strings.Cut(a.Changes[0].Message, "：")
		woke = append(woke, head)
	}))
	defer hook.Close()
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ctl.Close()
	cfg := &Config{ControlURL: ctl.URL, ReleaseRepo: "o/r", GitHubAPI: gh.URL, WebhookURL: hook.URL, WebhookSecret: "s", DataDir: t.TempDir()}
	m, err := newMonitor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	m.p.now = m.now
	for i, s := range []struct {
		run     int64
		verdict string
		verify  string
		want    string
	}{
		{1, "unclaimed:v2026.12.1796952770", "", "unclaimed:v2026.12.1796952770"},
		{1, "unclaimed:v2026.12.1796952770", "", ""}, // 同一个 run
		{2, "unclaimed:v2026.12.1796952770", "", ""}, // 叫过了
		{3, "none", "", ""},
		{4, "ready:aaaaaaaaaaaa", "", ""}, // 撤掉的结论不再认
		{5, "none", "", ""},
		{6, "none", "", ""},
		{7, "none", "", ""},
		{8, "stuck:v2026.12.1796952771", "", "stuck:v2026.12.1796952771"},
		{9, "stuck:bad;rm", "", ""}, // 形状不对的不认
		{10, "none", "none", ""},
		{11, "stuck:v2026.12.1", "unverified:v2026.12.2", "stuck:v2026.12.1"}, // 旧 run 的核验步骤不再叫
		{12, "none", "error", ""},
		{0, "", "", ""},      // 读不到成功的 run：2 小时内不叫
		{0, "", "", ""},      // 2 小时
		{0, "", "", "error"}, // 超过 2 小时：兜底停了
		{0, "", "", ""},      // 同一段停摆只叫一次
		{19, "none", "none", ""},
	} {
		runID, verdict, verify, woke = s.run, s.verdict, s.verify, nil
		now = now.Add(time.Hour)
		runAt = now
		m.tick(context.Background())
		if got := strings.Join(woke, ","); got != s.want {
			t.Fatalf("step %d (run %d %s): woke %q, want %q", i, s.run, s.verdict, got, s.want)
		}
	}
}

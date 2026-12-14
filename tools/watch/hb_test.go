package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestGateEscalation(t *testing.T) {
	s := &store{Checks: map[string]*checkState{}}
	now := time.Now()
	check := func(gate, ids string, want int) {
		t.Helper()
		now = now.Add(time.Minute)
		r, _ := gateResult(beat{Gate: gate, GateServer: ids}, stateDown)
		if got := s.apply(now, []result{r}); len(got) != want {
			t.Fatalf("%s %s: want %d notifications, got %+v", gate, ids, want, got)
		}
	}
	check("hold", "a", 1)
	check("hold", "a", 0)
	check("hold", "a,b", 1)
	check("hold", "b,a", 0)
	check("hold", "a", 0)
	check("bad", "a", 1)
	check("bad", "a", 0)
	check("bad", "", 1)
	check("ok", "", 1)
	check("hold", "a", 1)
	check("bad", "", 1)
	check("bad", "a", 1)
}

// 暂停或判坏的服务器多到几十台时心跳照收（12-12 生产：34 台暂停，整条心跳回 400，探测站误报生产机失联、也丢了 gate=hold）。
// 旧版 healthcheck.sh 发全部 id（这里 100 台）；新版只发前 5 个加 gate_count。两种都要收下，告警里列前 5 台和总数。
func TestHeartbeatCarriesManyGateServers(t *testing.T) {
	token := strings.Repeat("g", 40)
	hb := newHBServer(token, t.TempDir())
	hb.now = func() time.Time { return time.Date(2026, 12, 12, 6, 9, 0, 0, time.UTC) }
	srv := httptest.NewServer(hb)
	defer srv.Close()
	post := func(v url.Values) int {
		resp, err := http.PostForm(srv.URL+"/hb/"+token, v)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	ids := make([]string, 100)
	errs := make([]string, 20)
	for i := range ids {
		ids[i] = fmt.Sprintf("0190a0b1-0000-7000-8000-%012d", i+1)
	}
	for i := range errs {
		errs[i] = fmt.Sprintf("err-%012x", i)
	}
	full := url.Values{"status": {"alert"}, "problems": {"3"}, "maint": {"node-wave"}, "gate": {"hold"},
		"gate_server": {strings.Join(ids, ",")}, "errs": {strings.Join(errs, ",")}, "round": {"v2026.12.1"},
		"progress": {"v2026.12.2,3,0,1797071921"}, "upgrade": {"pandora-upgrade-20261212T010000Z-77,v2026.12.2,rolled-back"},
		"freeze": {"rollback-failed,v2026.12.2,20261212T010000Z-77"}}
	if c := post(full); c != 204 {
		t.Fatalf("old healthcheck with 100 held servers got %d", c)
	}
	// 经监控端回读（限 4096 字节）再判，不直接看 hb.last
	p := &prober{cfg: &Config{HeartbeatBase: srv.URL, HeartbeatToken: token}, client: newHTTPClient(), now: hb.now}
	_, b := p.heartbeatCheck(context.Background())
	r, ok := gateResult(b, stateOK)
	if !ok || r.State != stateDown || !strings.Contains(r.Message, ids[4]+" 等 100 台") || strings.Contains(r.Message, ids[5]) {
		t.Fatalf("hold gate with 100 servers: %+v", r)
	}
	if c := post(url.Values{"status": {"alert"}, "problems": {"1"}, "gate": {"bad"},
		"gate_server": {strings.Join(ids[:5], ",")}, "gate_count": {"34"}}); c != 204 {
		t.Fatalf("new healthcheck with gate_count got %d", c)
	}
	if r, _ := gateResult(hb.last, stateOK); !strings.Contains(r.Message, "健康闸判坏：服务器 "+ids[0]) || !strings.Contains(r.Message, "等 34 台") {
		t.Fatalf("bad gate with gate_count: %+v", r)
	}
	if c := post(url.Values{"status": {"alert"}, "problems": {"1"}, "gate": {"bad"}, "gate_server": {ids[0]}, "gate_count": {"x"}}); c != 400 {
		t.Fatalf("bad gate_count got %d", c)
	}
	v := url.Values{"status": {"ok"}, "problems": {"0"}, "gate": {"hold"}, "gate_server": {ids[0]}, "gate_recheck": {"1"}}
	if post(v) != 204 {
		t.Fatal("复查心跳被拒")
	}
	_, b = p.heartbeatCheck(context.Background())
	if g, ok := gateResult(b, stateOK); !ok || g.State != stateUnknown {
		t.Fatalf("复查中不能报恢复或判坏: %+v", g)
	}
	p.now = func() time.Time { return hb.now().Add(3 * time.Minute) }
	_, b = p.heartbeatCheck(context.Background())
	if g, _ := gateResult(b, stateOK); g.State != stateDown {
		t.Fatal("缓存的复查必须到期")
	}
	v.Del("gate_recheck")
	v.Set("gate_only", "1")
	v.Set("status", "alert")
	for n, want := range map[string]string{"1": stateOK, "2": stateDown} {
		v.Set("problems", n)
		if post(v) != 204 {
			t.Fatal("暂停心跳被拒")
		}
		h, b := p.heartbeatCheck(context.Background())
		if g, _ := gateResult(b, stateOK); h.State != want || g.State != stateDown {
			t.Fatalf("%s 个问题：心跳与健康闸应分别判定: %+v %+v", n, h, g)
		}
	}
}

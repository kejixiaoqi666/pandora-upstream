package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSampleWakeAfterRestart(t *testing.T) {
	ctx := context.Background()
	start := time.Unix(1800000000, 0).UTC()
	now := start
	token := strings.Repeat("h", 40)
	hb := newHBServer(token, t.TempDir())
	hb.now = func() time.Time { return now }
	relay := httptest.NewServer(hb)
	defer relay.Close()
	post := func(samples string) {
		resp, err := http.PostForm(relay.URL+"/hb/"+token, url.Values{"status": {"ok"}, "problems": {"0"}, "samples": {samples}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatal(resp.Status)
		}
	}
	const wait = "aaaaaaaaaaaaaaaa.de5eeb2f137f77ab.1800000000"
	page := wait
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/runs") {
			fmt.Fprintf(w, `{"workflow_runs":[{"id":%d,"created_at":%q}]}`, now.Unix(), now.Format(time.RFC3339))
			return
		}
		fmt.Fprintf(w, `{"jobs":[{"steps":[{"name":"结论 none","conclusion":"success"},{"name":"样本 none","conclusion":"success"},{"name":"样本 %s","conclusion":"success"}]}]}`, page)
	}))
	defer gh.Close()
	sent := make(chan string, 10)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if isPing(body) {
			return
		}
		var alert Alert
		if json.Unmarshal(body, &alert) != nil || len(alert.Changes) != 1 || alert.Changes[0].Kind != "verify" {
			t.Errorf("unexpected alert %s", body)
			return
		}
		sent <- alert.Changes[0].Message
	}))
	defer hook.Close()
	cfg := &Config{HeartbeatBase: relay.URL, HeartbeatToken: token, ControlURL: gh.URL, ReleaseRepo: "o/r", GitHubAPI: gh.URL, WebhookURL: hook.URL, WebhookSecret: "s", DataDir: t.TempDir()}
	run := func(elapsed time.Duration, want int) {
		now = start.Add(elapsed)
		if elapsed > 2*time.Minute {
			post("")
		}
		m, err := newMonitor(cfg)
		if err != nil {
			t.Fatal(err)
		}
		m.now = hb.now
		m.p.now = m.now
		m.tick(ctx)
		if len(sent) != want {
			t.Fatalf("%v: got %d notifications, want %d", elapsed, len(sent), want)
		}
		if want == 1 {
			if msg := <-sent; msg != "unverified:sample.aaaaaaaaaaaaaaaa" {
				t.Fatal(msg)
			}
		}
	}
	post("bad")
	run(0, 0)
	post("de5eeb2f137f77ab:1800000000,ea93f3d6ad230ff3:1800000001,de5eeb2f137f77ab:1800001000")
	run(time.Minute, 0)
	post("de5eeb2f137f77ab:1800000001")
	run(2*time.Minute, 1) // 收件端返回成功，却丢了消息。重启后心跳不再携带样本。
	run(121*time.Minute, 0)
	run(122*time.Minute, 1)
	page = "none"
	run(242*time.Minute, 0)
}

func TestNodeSamples(t *testing.T) {
	m, err := newMonitor(&Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1800000001, 0)
	m.reportSamples(context.Background(), map[string]string{"[vless]alpha": "", "beta": "timeout"}, now)
	if len(m.st.Samples) != 1 || m.st.Samples["8da4c64242b0a4a9"] != now.Unix() {
		t.Fatal(m.st.Samples)
	}
}

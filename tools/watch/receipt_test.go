package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type telegramTransport func(*http.Request) (*http.Response, error)

func (f telegramTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReceiptPolling(t *testing.T) {
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	refs := map[string]string{"prod/v1.0.0": "ok"}
	runs := `[]`
	steps := `[]`
	broken := false
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/o/r/")
		switch {
		case strings.HasPrefix(path, "git/matching-refs/tags/"):
			prefix := strings.TrimPrefix(path, "git/matching-refs/tags/")
			var list []string
			for tag := range refs {
				if strings.HasPrefix(tag, prefix) {
					list = append(list, fmt.Sprintf(`{"ref":"refs/tags/%s","object":{"type":"tag","sha":%q}}`, tag, fmt.Sprintf("%040x", []byte(tag))))
				}
			}
			fmt.Fprintf(w, "[%s]", strings.Join(list, ","))
		case strings.HasPrefix(path, "git/tags/"):
			if broken {
				http.Error(w, "retry", 503)
				return
			}
			for tag, status := range refs {
				if path == fmt.Sprintf("git/tags/%040x", []byte(tag)) {
					if status == "ok" {
						status += `\n\nfirst_ready=1797379201`
					}
					fmt.Fprintf(w, `{"tag":%q,"tagger":{"date":%q},"message":"面板回执 %040d pandora-upgrade-20261216T000000Z %s\n"}`, tag, now.Format(time.RFC3339), 1, status)
					return
				}
			}
		case path == "actions/workflows/panel-receipt.yml/runs":
			fmt.Fprintf(w, `{"workflow_runs":%s}`, runs)
		case path == "actions/workflows/release-watch.yml/runs" && steps != "[]":
			fmt.Fprintf(w, `{"workflow_runs":[{"id":2,"created_at":%q}]}`, now.Format(time.RFC3339))
		case path == "actions/runs/2/jobs":
			fmt.Fprintf(w, `{"jobs":[{"steps":%s}]}`, steps)
		case path == "":
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	cfg := &Config{ControlURL: gh.URL + "/repos/o/r/", GitHubAPI: gh.URL, ReleaseRepo: "o/r", TGToken: "test", TGChat: "test", DataDir: t.TempDir()}
	fail := false
	tick := func(want ...string) {
		t.Helper()
		m, err := newMonitor(cfg)
		if err != nil {
			t.Fatal(err)
		}
		m.now = func() time.Time { return now }
		var got []string
		m.n.client = &http.Client{Transport: telegramTransport(func(r *http.Request) (*http.Response, error) {
			got = append(got, r.FormValue("text"))
			code := 200
			if fail {
				code = 503
			}
			return &http.Response{StatusCode: code, Body: http.NoBody}, nil
		})}
		m.tick(context.Background())
		if len(got) != len(want) {
			t.Fatalf("got %q want %q", got, want)
		}
		for _, part := range want {
			if !strings.Contains(strings.Join(got, "\n"), part) {
				t.Fatalf("got %q want %q", got, want)
			}
		}
	}
	tick()
	refs["prod/v1.0.1"] = "ok"
	broken = true
	tick()
	broken = false
	fail = true
	tick("v1.0.1")
	fail = false
	tick("业务")
	tick()
	now = now.Add(15 * time.Hour)
	refs["prod/v1.0.2"] = "ok"
	refs["prod-failed/v1.0.1"] = "rolled-back"
	refs["prod-failed/v1.0.3"] = "failed"
	runs = `[{"id":12,"conclusion":"success"},{"id":11,"conclusion":"failure"}]`
	steps = `[{"name":"结论 stuck:v1.0.4","conclusion":"success"},{"name":"核验 unverified:v1.0.5","conclusion":"success"}]`
	tick("回滚", "失败", "Panel receipt", "v1.0.4", "v1.0.5")
	now = now.Add(9 * time.Hour)
	tick()
	refs["prod/v1.0.6"] = "ok"
	fail = true
	tick("v1.0.6")
	fail = false
	refs["prod-failed/v1.0.6"] = "rolled-back"
	refs["prod-failed/v1.0.7"] = "ok" // 前缀与回执不符
	tick("回滚")
	tick()
	steps = "[]" // release-watch 读不到，Panel receipt 仍独立报错
	runs = `[{"id":13,"conclusion":"failure"}]`
	tick("/runs/13")
	tick()
}

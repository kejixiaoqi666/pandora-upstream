package service

import (
	"strings"
	"testing"
)

func TestSanitizeProbePath(t *testing.T) {
	cases := map[string]string{
		"/.env":                                 "/.env",
		"/wp-login.php?x=1":                     "/wp-login.php",
		"/a1b2c3d4e5f6/Tok_en-abcdefghijklmnop": "/***/***",
		"/deadbeef12/x":                         "/***/x",
		"/admin/长路径":                            "/admin/???",
		"/a/b/c/d/e/f/g/h":                      "/a/b/c/d/e/f/…",
		"":                                      "/",
		"/" + strings.Repeat("z", 15) + "/phpinfo": "/" + strings.Repeat("z", 15) + "/phpinfo",
	}
	for in, want := range cases {
		if got := sanitizeProbePath(in); got != want {
			t.Errorf("%q → %q，要 %q", in, got, want)
		}
	}
	long := sanitizeProbePath("/" + strings.Repeat("a.", 25) + "/" + strings.Repeat("b.", 20) + "/" + strings.Repeat("c.", 20) + "/" + strings.Repeat("d.", 20))
	if len(long) > probePathMax {
		t.Errorf("过长：%d", len(long))
	}
}

func TestProbeUAClass(t *testing.T) {
	cases := map[string]string{
		"":                           "empty",
		"curl/8.1":                   "curl",
		"Mozilla/5.0 zgrab/0.x":      "zgrab",
		"Mozilla/5.0 (X11) Firefox":  "browser",
		"somethingelse":              "other",
		"Go-http-client/1.1":         "go-http-client",
		"Mozilla/5.0 (compatible; )": "browser",
	}
	for in, want := range cases {
		if got := probeUAClass(in); got != want {
			t.Errorf("%q → %q，要 %q", in, got, want)
		}
	}
}

func TestProbeFlushAndReport(t *testing.T) {
	e := newPGEnv(t)
	for i := 0; i < 3; i++ {
		e.svc.NoteProbe(e.ctx, "203.0.113.7", "curl/8", "/.env")
	}
	e.svc.NoteProbe(e.ctx, "203.0.113.8", "Mozilla/5.0", "/.env")
	e.svc.NoteProbe(e.ctx, "203.0.113.7", "curl/8", "/a1b2c3d4e5f6a7b8/secret-token-abcdefghij")
	e.svc.flushProbes(e.ctx)
	// 再来一批：次数累加
	e.svc.NoteProbe(e.ctx, "203.0.113.9", "curl/8", "/.env")
	e.svc.flushProbes(e.ctx)

	r, err := e.svc.ProbeReportOf(e.ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if r.Hits != 6 || len(r.Rows) != 2 {
		t.Fatalf("合计 %d 条 %d 行：%+v", r.Hits, len(r.Rows), r)
	}
	top := r.Rows[0]
	if top.Path != "/.env" || top.Hits != 5 || len(top.Classes) != 2 || top.Classes[0].Name != "curl" || top.Classes[0].N != 4 {
		t.Fatalf("头部路径：%+v", top)
	}
	if r.Rows[1].Path != "/***/***" {
		t.Fatalf("令牌形状的段该打码：%q", r.Rows[1].Path)
	}
	if _, err := e.svc.ProbeReportOf(e.ctx, 0); err == nil {
		t.Fatal("days=0 该报错")
	}
}

package webapp

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func stageRelease(t *testing.T, dir, label string) string {
	t.Helper()
	stage := t.TempDir()
	var manifest strings.Builder
	for _, domain := range []string{"admin", "customer"} {
		if err := os.MkdirAll(filepath.Join(stage, domain, "assets"), 0755); err != nil {
			t.Fatal(err)
		}
		index := `<head><title>default</title><meta name="pandora-app" content="` + domain + `"><script type="module" src="./assets/main.js"></script><link rel="stylesheet" href="./assets/main.css"></head><body><div id="root"></div></body>`
		for _, f := range []struct{ name, body string }{{"assets/_lazy.js", domain + label}, {"assets/main.css", "body{}"}, {"assets/main.js", "export{}"}, {"index.html", index}} {
			name := domain + "/" + f.name
			if err := os.WriteFile(filepath.Join(stage, name), []byte(f.body), 0600); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256([]byte(f.body)), name)
		}
	}
	b := []byte(manifest.String())
	id := fmt.Sprintf("%x", sha256.Sum256(b))
	if err := os.WriteFile(filepath.Join(stage, "SHA256SUMS"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "releases"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, filepath.Join(dir, "releases", id)); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReleaseSwitch(t *testing.T) {
	dir := t.TempDir()
	s := &Releases{Dir: dir}
	current := filepath.Join(dir, "current")
	activate := func(id string) {
		t.Helper()
		if err := os.WriteFile(current+".new", []byte(id+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(current+".new", current); err != nil {
			t.Fatal(err)
		}
	}
	base := fstest.MapFS{"index.html": {Data: []byte("embedded")}, "assets/main.js": {Data: []byte("builtin")}}
	customer := Handler(base, s.For("customer"), WithIndexMeta(func(context.Context) IndexMeta { return IndexMeta{Title: "test site"} }), WithHome(func(context.Context) (Home, bool) { return Home{SiteName: "test site"}, true }), WithExtraSources(func(context.Context) ExtraSources { return ExtraSources{Frame: []string{"'self'"}} }))
	admin := Handler(base, s.For("admin"))
	check := func(id string) {
		t.Helper()
		for _, h := range []http.Handler{customer, admin} {
			r := serve(h, "GET", "/", nil)
			if got := r.Header().Get("X-Pandora-Web-Version"); r.Code != 200 || got != id {
				t.Fatalf("want %s got %d %s", id, r.Code, got)
			}
		}
	}
	check("embedded")
	a, b := stageRelease(t, dir, "A"), stageRelease(t, dir, "B")
	activate(a)
	check(a)
	r := serve(customer, "GET", "/", nil)
	for _, want := range []string{"<title>test site</title>", `id="ph-home"`, "./assets/v/" + a + "/main.js"} {
		if !strings.Contains(r.Body.String(), want) {
			t.Fatal(want)
		}
	}
	if !strings.Contains(r.Header().Get("Content-Security-Policy"), "frame-src 'self'") {
		t.Fatal("missing CSP")
	}
	conditional := http.Header{"If-None-Match": {r.Header().Get("ETag")}}
	activate(b)
	check(b)
	if serve(customer, "GET", "/", conditional).Code != 200 {
		t.Fatal("stale rendered index")
	}
	bad := stageRelease(t, dir, "bad")
	if err := os.Remove(filepath.Join(dir, "releases", bad, "admin/assets/_lazy.js")); err != nil {
		t.Fatal(err)
	}
	activate(bad)
	check(b)
	activate("../bad")
	check(b)
	activate(a)
	check(a)
	if serve(customer, "GET", "/", conditional).Code != 304 {
		t.Fatal("rollback ETag")
	}
	if err := os.Remove(current); err != nil {
		t.Fatal(err)
	}
	check("embedded")
	for url, want := range map[string]string{"/assets/main.js": "builtin", "/assets/v/" + a + "/_lazy.js": "customerA", "/assets/v/" + b + "/_lazy.js": "customerB"} {
		got := serve(customer, "GET", url, nil)
		if got.Body.String() != want || got.Header().Get("Cache-Control") != assetCache {
			t.Fatal(url)
		}
	}
	for _, url := range []string{"/assets/v/" + bad + "/main.js", "/assets/v/" + a + "/../index.html", "/assets/v/" + a + "/SHA256SUMS"} {
		if serve(admin, "GET", url, nil).Code != 404 {
			t.Fatal(url)
		}
	}
}

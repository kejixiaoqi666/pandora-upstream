package webapp

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebDelivery(t *testing.T) {
	// 用真实打包脚本生成两版；可信 ID 由夹具独立计算。
	root := t.TempDir()
	script, err := os.ReadFile("../../../deploy/build-web.sh")
	if err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(root, "deploy/build-web.sh")
	if err := os.MkdirAll(filepath.Dir(build), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(build, script, 0755); err != nil {
		t.Fatal(err)
	}
	pack := func(label string) (string, string) {
		id := stageRelease(t, root, label)
		dist := filepath.Join(root, "frontend/dist")
		if err := os.MkdirAll(filepath.Dir(dist), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(root, "releases", id), dist); err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dist)
		if out, err := exec.Command("bash", build, root, label).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		archive := filepath.Join(root, "pandora-web_"+label+".tar.gz")
		if b, err := os.ReadFile(archive + ".manifest.sha256"); err != nil || string(b) != id+"  SHA256SUMS\n" {
			t.Fatal(string(b), err)
		}
		return archive, id
	}
	a, aid := pack("a")
	b, bid := pack("b")
	s := &Releases{Dir: t.TempDir(), Build: "one"}
	run := func(want string, args ...string) {
		t.Helper()
		if got, err := s.Deploy(args); err != nil || got != want {
			t.Fatalf("%v: %s %v", args, got, err)
		}
	}
	run("embedded", "status")
	run(aid, "install", a, aid)
	run(aid, "install", a, aid)
	for _, args := range [][]string{{"install", b, aid}, {"install", b, "../bad"}, {"rollback", bid}, {"rollback", strings.Repeat("0", 64)}} {
		if _, err := s.Deploy(args); err == nil {
			t.Fatal(args)
		}
		run(aid, "status")
	}
	run(bid, "install", b, bid)
	s.Build = "two"
	run("embedded", "status")
	s.Build = "one"
	run(bid, "status")
	run(aid, "rollback", aid)
	run("embedded", "rollback", "embedded")
	if string(s.asset(bid, "admin/assets/_lazy.js")) != "adminb" {
		t.Fatal("旧分包丢失")
	}
}

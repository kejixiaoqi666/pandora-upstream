package upgrade

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

type blockedUnit struct{ fakeService }

func (*blockedUnit) PrepareReload(context.Context, string) error { return errors.New("custom unit") }

func TestMigrationFailureBeforeSwap(t *testing.T) {
	e := newHelperEnv(t)
	s := &blockedUnit{}
	e.helper.Service = s
	e.stage()
	if err := e.helper.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, err := e.readResult()
	if err != nil || r == nil || !strings.Contains(r.Detail, "custom unit") || s.restarts != 0 {
		t.Fatalf("result=%+v err=%v restarts=%d", r, err, s.restarts)
	}
	e.assertBinWant(helperOldBin)
	if _, err := os.Stat(e.bin + ".prev"); !os.IsNotExist(err) {
		t.Fatal("不应改动上一版")
	}
}

func TestLegacyDropIn(t *testing.T) {
	unit, err := os.ReadFile("../release/" + MainUnit)
	if err != nil {
		t.Fatal(err)
	}
	legacy := string(unit)
	for line := range strings.SplitSeq(reloadSettings, "\n") {
		if line != "" && line != "[Service]" && !strings.HasSuffix(line, "=") {
			legacy = strings.Replace(legacy, line+"\n", "", 1)
		}
	}
	// 只在临时目录执行固定脚本，不调 systemctl。把 root 检查映射到测试用户。
	dir := t.TempDir()
	u := dir + "/" + MainUnit
	f := dir + "/" + MainUnit + ".d/50-pandora-reload.conf"
	script := strings.ReplaceAll(installReload, "/etc/systemd/system", `"$1"`)
	script = strings.Replace(script, "in /etc /etc/systemd ", "in ", 1)
	script = strings.Replace(script, `= 0 &&`, `= `+strconv.Itoa(os.Getuid())+` &&`, 1)
	run := func(success bool) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-s", "--", dir)
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); (err == nil) != success {
			t.Fatalf("成功预期 %v: %v %s", success, err, out)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(u, legacy+"# custom\n")
	run(false)
	write(u, legacy)
	run(true)
	before, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	run(true)
	after, err := os.Stat(f)
	if err != nil || !os.SameFile(before, after) || after.Mode().Perm() != 0o600 {
		t.Fatal("重跑应复用原文件，不能放宽权限")
	}
	if data, err := os.ReadFile(f); err != nil || string(data) != reloadSettings {
		t.Fatal("迁移配置与发布单元不一致")
	}
	write(f, "custom")
	run(false)
	if data, err := os.ReadFile(f); err != nil || string(data) != "custom" {
		t.Fatal("覆盖了自定义 drop-in")
	}
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(u, f); err != nil {
		t.Fatal(err)
	}
	run(false)
	if data, err := os.ReadFile(u); err != nil || string(data) != legacy {
		t.Fatal("主单元发生改变")
	}
}

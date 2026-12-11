package config

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 本机运维套接字的路径有三处要对上：serve 单元给的环境变量、单元给的运行目录、pandora fleet 缺省连的 DefaultOpsSocket。
// 目录权限是鉴权的一半（另一半是程序把套接字文件收成 0600）：放宽它要过这条。
func TestServeUnitOpsSocketMatchesDefault(t *testing.T) {
	unit := filepath.Join("..", "..", "..", "deploy", "systemd", "pandora-serve.service")
	b, err := os.ReadFile(unit)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := unitEnvValue(string(b), "PANDORA_HTTP_OPS_SOCKET")
	if err != nil || !found {
		t.Fatalf("单元里没有 PANDORA_HTTP_OPS_SOCKET：found=%v err=%v", found, err)
	}
	if got != DefaultOpsSocket {
		t.Fatalf("单元给的套接字 %q 与 DefaultOpsSocket %q 不同：pandora fleet 缺省会连不上", got, DefaultOpsSocket)
	}
	directive := func(name string) string {
		m := regexp.MustCompile(`(?m)^`+name+`=(.*)$`).FindAllStringSubmatch(string(b), -1)
		if len(m) != 1 {
			t.Fatalf("单元里 %s 应恰好出现一次，实际 %d 次", name, len(m))
		}
		return strings.TrimSpace(m[0][1])
	}
	if dir := "/run/" + directive("RuntimeDirectory"); dir != path.Dir(DefaultOpsSocket) {
		t.Fatalf("运行目录 %s 不是套接字所在的目录 %s", dir, path.Dir(DefaultOpsSocket))
	}
	if mode := directive("RuntimeDirectoryMode"); mode != "0750" {
		t.Fatalf("运行目录权限应是 0750（别的账号进不去），实际 %s", mode)
	}
	if user, group := directive("User"), directive("Group"); user != "pandora" || group != "pandora" {
		t.Fatalf("运行目录的属主随 User/Group，应是 pandora:pandora，实际 %s:%s", user, group)
	}
}

// 缺省不监听；环境变量给了就用；不是规范的绝对路径启动失败。
func TestOpsSocketConfig(t *testing.T) {
	setMinimalValidEnv(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.Ops.Socket != "" {
		t.Fatalf("缺省应不监听，实际 %q", cfg.HTTP.Ops.Socket)
	}

	t.Setenv("PANDORA_HTTP_OPS_SOCKET", DefaultOpsSocket)
	if cfg, err = Load(""); err != nil || cfg.HTTP.Ops.Socket != DefaultOpsSocket {
		t.Fatalf("环境变量没生效：%q %v", cfg.HTTP.Ops.Socket, err)
	}

	for _, bad := range []string{"ops.sock", "run/ops.sock", "/run/pandora/../ops.sock", "/run/pandora/", "/"} {
		t.Setenv("PANDORA_HTTP_OPS_SOCKET", bad)
		if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "http.ops.socket") {
			t.Errorf("%q 应被拒：%v", bad, err)
		}
	}
}

package main

import (
	"os"
	"strings"
	"testing"
)

// 内核层防御助手的 systemd 单元是安全边界的一部分（DEF-502：不联网、最小能力）：加固项不能被无意改掉。
func unitDirectives(t *testing.T, path string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("%s 里有看不懂的行：%q", path, line)
		}
		out[k] = append(out[k], v)
	}
	return out
}

func TestDefenseHelperUnitIsHardened(t *testing.T) {
	d := unitDirectives(t, "release/pandora-native-defense.service")
	want := map[string]string{
		"ExecStart":               "/usr/local/bin/pandora-native defense-apply",
		"User":                    "root",
		"Type":                    "oneshot",
		"NoNewPrivileges":         "true",
		"ProtectSystem":           "strict",
		"ProtectHome":             "true",
		"PrivateTmp":              "true",
		"PrivateDevices":          "true",
		"CapabilityBoundingSet":   "CAP_NET_ADMIN CAP_DAC_OVERRIDE",
		"RestrictAddressFamilies": "AF_NETLINK",
		"MemoryDenyWriteExecute":  "true",
		"ProtectKernelModules":    "true",
		"ProtectKernelTunables":   "true",
		"RestrictNamespaces":      "true",
		"LockPersonality":         "true",
		"UMask":                   "0077",
		"StartLimitIntervalSec":   "30",
		"StartLimitBurst":         "20",
		"StateDirectory":          "pandora-native-defense",
		"StateDirectoryMode":      "0700",
	}
	for k, v := range want {
		if got := d[k]; len(got) != 1 || got[0] != v {
			t.Errorf("%s 应为 %q，实际 %q", k, v, got)
		}
	}
	// 必须留在宿主网络命名空间里（nft 改的是宿主的表），不能 PrivateNetwork
	if _, ok := d["PrivateNetwork"]; ok {
		t.Error("助手要改宿主的 nft 表，不能 PrivateNetwork")
	}
	// 只能写自己的状态目录与规则目录
	if got := d["ReadWritePaths"]; len(got) != 1 || got[0] != "-/var/lib/pandora-native/defense" {
		t.Errorf("ReadWritePaths 只能是规则目录：%q", got)
	}
	// 不联网：不放行 INET，也不加网络能力以外的能力
	for _, fam := range strings.Fields(d["RestrictAddressFamilies"][0]) {
		if fam != "AF_NETLINK" {
			t.Errorf("助手不该放行 %s", fam)
		}
	}
}

func TestDefenseHelperPathAndTimerPointAtTheService(t *testing.T) {
	p := unitDirectives(t, "release/pandora-native-defense.path")
	if got := p["PathChanged"]; len(got) != 1 || got[0] != "/var/lib/pandora-native/defense/rules.json" {
		t.Errorf("path 单元应监视规则文件：%q", got)
	}
	if got := p["Unit"]; len(got) != 1 || got[0] != "pandora-native-defense.service" {
		t.Errorf("path 单元触发的服务不对：%q", got)
	}
	tm := unitDirectives(t, "release/pandora-native-defense.timer")
	if got := tm["Unit"]; len(got) != 1 || got[0] != "pandora-native-defense.service" {
		t.Errorf("timer 触发的服务不对：%q", got)
	}
	if got := tm["OnUnitActiveSec"]; len(got) != 1 || got[0] != "60s" {
		t.Errorf("timer 间隔应为 60 秒：%q", got)
	}
}

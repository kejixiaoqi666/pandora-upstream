package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 安装脚本的系统参数测试：drop-in 只调大不调小、网络质量参数只补缺且只做一次。
// 与 pdnd_install_script_test.go 同包同主题，只是为了控制单文件行数而拆出。

// 系统参数：在桩 sysctl 上只跑那一段函数，看 drop-in 的内容——缺的补上、小的调大、
// 机器上已有更大的值原样保留（只调大不调小），并且立即应用一次。
func TestInstallScriptSysctlDropInOnlyRaises(t *testing.T) {
	bash := bashOrSkip(t)
	script := writeRenderedScript(t)
	root := t.TempDir()
	fakeBin := filepath.Join(root, "bin")
	if err := os.MkdirAll(fakeBin, 0o700); err != nil {
		t.Fatal(err)
	}
	applied := filepath.Join(root, "applied")
	// 当前值：conntrack 只有 1c1g 镜像的 8192；somaxconn、wmem_max 已经比目标大；
	// 端口范围由 PORT_RANGE 给；netdev_max_backlog 读不到（模块未加载之类）。
	stub := `#!/bin/sh
if [ "$1" = "-n" ]; then
  case "$2" in
    net.netfilter.nf_conntrack_max) echo 8192 ;;
    net.core.somaxconn) echo 131072 ;;
    net.ipv4.tcp_max_tw_buckets) echo 32768 ;;
    net.ipv4.tcp_max_syn_backlog) echo 4096 ;;
    net.core.rmem_max) echo 212992 ;;
    net.core.wmem_max) echo 33554432 ;;
    net.ipv4.ip_local_port_range) printf '%s\n' "$PORT_RANGE" ;;
    *) exit 1 ;;
  esac
  exit 0
fi
echo "$*" >> "` + applied + `"
`
	if err := os.WriteFile(filepath.Join(fakeBin, "sysctl"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	hashsize := filepath.Join(root, "hashsize")
	if err := os.WriteFile(hashsize, []byte("2048\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sysctlDir, modprobeDir := filepath.Join(root, "sysctl.d"), filepath.Join(root, "modprobe.d")
	tune := func(portRange string) string {
		t.Helper()
		out, code := runLib(t, bash, script, `pandora_tune_sysctl`, []string{
			"PATH=" + fakeBin + ":" + os.Getenv("PATH"),
			"PANDORA_SYSCTL_DIR=" + sysctlDir,
			"PANDORA_MODPROBE_DIR=" + modprobeDir,
			"PANDORA_CONNTRACK_HASHSIZE_PATH=" + hashsize,
			"PORT_RANGE=" + portRange,
		})
		if code != 0 {
			t.Fatalf("sysctl 段执行失败：%d\n%s", code, out)
		}
		raw, err := os.ReadFile(filepath.Join(sysctlDir, "90-pandora-native.conf"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	// 本地端口范围：上限放到 65535，下限原样保留但不低于 10240。下限压到 1024 时，出站连接的源端口
	// 会占到本机服务的监听端口，服务重启 bind 失败（12-11 生产面板 serve 绑 :9444 失败、重启 12 次）；
	// 旧版写过的 1024 重装时收回。
	for _, tc := range []struct{ cur, want string }{
		{"1024\t65535", "10240 65535"},
		{"10240\t65535", "10240 65535"},
	} {
		if conf := tune(tc.cur); !strings.Contains(conf, "net.ipv4.ip_local_port_range = "+tc.want+"\n") {
			t.Fatalf("端口范围 %q 应写成 %q：\n%s", tc.cur, tc.want, conf)
		}
	}
	conf := tune("32768\t60999")
	for _, line := range []string{
		"net.netfilter.nf_conntrack_max = 524288",
		"net.ipv4.tcp_max_tw_buckets = 262144",
		"net.core.somaxconn = 131072", // 已有更大的值，不调小
		"net.ipv4.tcp_max_syn_backlog = 65535",
		"net.core.rmem_max = 16777216",
		"net.core.wmem_max = 33554432", // 已有更大的值，不调小
		"net.core.netdev_max_backlog = 16384",
		"net.ipv4.ip_local_port_range = 32768 65535",
		"net.ipv4.tcp_tw_reuse = 1",
	} {
		if !strings.Contains(conf, line+"\n") {
			t.Fatalf("drop-in 缺少 %q：\n%s", line, conf)
		}
	}
	modprobe, err := os.ReadFile(filepath.Join(modprobeDir, "pandora-native.conf"))
	if err != nil || strings.TrimSpace(string(modprobe)) != "options nf_conntrack hashsize=131072" {
		t.Fatalf("modprobe 参数=%q err=%v", modprobe, err)
	}
	if got, _ := os.ReadFile(hashsize); strings.TrimSpace(string(got)) != "131072" {
		t.Fatalf("已加载的 conntrack hashsize 应立即调大，got %q", got)
	}
	if got, _ := os.ReadFile(applied); !strings.Contains(string(got), "-e -p "+filepath.Join(sysctlDir, "90-pandora-native.conf")) {
		t.Fatalf("drop-in 应立即应用一次（-e 忽略未加载模块的键），got %q", got)
	}
}

// 网络质量参数（bbr、缓冲、队列）交给节点端的 net-tune 子命令（pdnd/nettune，规则与测试在那边）：
// 系统参数段结束后调用已装好的二进制；它失败只告警、不让安装失败；二进制不在时跳过。
func TestInstallScriptCallsNetTune(t *testing.T) {
	bash := bashOrSkip(t)
	script := writeRenderedScript(t)
	for _, tc := range []struct {
		name    string
		binBody string // 空表示不放二进制
		wantLog bool
		wantErr string
	}{
		{name: "调用 net-tune", binBody: "#!/bin/sh\necho \"$*\" >> \"$NETTUNE_LOG\"\n", wantLog: true},
		{name: "net-tune 失败不影响安装", binBody: "#!/bin/sh\necho \"$*\" >> \"$NETTUNE_LOG\"\nexit 1\n", wantLog: true, wantErr: "网络参数检测失败"},
		{name: "没有二进制就跳过"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fakeBin, installDir := filepath.Join(root, "bin"), filepath.Join(root, "install")
			for _, d := range []string{fakeBin, installDir} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			// 桩 sysctl：什么都读不到、写入成功，只为让系统参数段能跑完
			if err := os.WriteFile(filepath.Join(fakeBin, "sysctl"), []byte("#!/bin/sh\n[ \"$1\" = -n ] && exit 1\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			logFile := filepath.Join(root, "nettune.log")
			if tc.binBody != "" {
				if err := os.WriteFile(filepath.Join(installDir, "pandora-native"), []byte(tc.binBody), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			out, code := runLib(t, bash, script, `pandora_tune_sysctl`, []string{
				"PATH=" + fakeBin + ":" + os.Getenv("PATH"),
				"PANDORA_SYSCTL_DIR=" + filepath.Join(root, "sysctl.d"),
				"PANDORA_MODPROBE_DIR=" + filepath.Join(root, "modprobe.d"),
				"PANDORA_CONNTRACK_HASHSIZE_PATH=" + filepath.Join(root, "hashsize"),
				"PANDORA_INSTALL_DIR=" + installDir,
				"NETTUNE_LOG=" + logFile,
			})
			if code != 0 {
				t.Fatalf("系统参数段应成功：%d\n%s", code, out)
			}
			got, _ := os.ReadFile(logFile)
			if tc.wantLog && strings.TrimSpace(string(got)) != "net-tune" {
				t.Fatalf("应以 net-tune 调用二进制，记录=%q", got)
			}
			if !tc.wantLog && len(got) != 0 {
				t.Fatalf("没有二进制不该有调用记录：%q", got)
			}
			if tc.wantErr != "" && !strings.Contains(out, tc.wantErr) {
				t.Fatalf("应提示 %q：\n%s", tc.wantErr, out)
			}
		})
	}
}

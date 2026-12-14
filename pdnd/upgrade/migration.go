package upgrade

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const unitFile = "/etc/systemd/system/" + MainUnit
const reloadConf = unitFile + ".d/50-pandora-reload.conf"

// 旧安装的第一次 restart 没有 NOTIFY_SOCKET。daemon-reload 能改变 PID 1 接受
// 通知的策略，却不能改正在运行的进程环境。只给标准安装补系统管理器的通知地址。
func PrepareLegacyNotify() error {
	if os.Getenv("NOTIFY_SOCKET") != "" || os.Getenv("INVOCATION_ID") == "" {
		return nil
	}
	const socket = "/run/systemd/notify"
	fi, err := os.Lstat(socket)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s 不可用，请按新版单元配置 NotifyAccess=main 并在维护窗口重启", socket)
	}
	return os.Setenv("NOTIFY_SOCKET", socket)
}

// 保持与发布单元一致。清空再设定，避免安装器重装新版时执行两次。
const reloadSettings = `[Service]
NotifyAccess=main
ExecReload=
ExecReload=/usr/local/bin/pandora-native reload
ExecStop=
ExecStop=/bin/sh -c 'test "$${MAINPID:-0}" -gt 1 || exit 0; kill -TERM "$$MAINPID" || exit 0; while kill -0 "$$MAINPID" 2>/dev/null; do sleep 0.05; done'
`

// 旧助手的 /etc 只读。PID 1 另起一次性任务，只发布固定内容，不执行暂存件，
// 不接收请求参数。检查与发布在同一挂载空间，ln -T 排他发布，不替换已有文件。
// 两个摘要分别对应旧发布包与面板安装器默认输出（af7e253c）。
const installReload = `set -eu
export PATH=/usr/bin:/bin
umask 077
u=` + unitFile + `
d=$u.d
f=` + reloadConf + `
safe() {
  test ! -L "$1" && test "$(stat -c %u "$1")" = 0 && test $((0$(stat -c %a "$1") & 022)) = 0 || exit 11
}
for p in /etc /etc/systemd /etc/systemd/system "$u"; do safe "$p"; done
test -f "$u" && test "$(stat -c %h "$u")" = 1 || exit 12
case "$(sha256sum "$u")" in
  3b90e587090e841d8f106a27e0c6b06b5a493a76585f82080d45f36f14e8facd\ *|1ed4d868f71fe080d6a99e0e68fc8babf7915bf7bffb4a876d8006248b7470cc\ *) ;;
  *) echo '不是标准旧单元' >&2; exit 13;;
esac
if ! test -d "$d"; then mkdir "$d"; fi
safe "$d"
for p in "$d"/*.conf; do
  if test -e "$p" || test -L "$p"; then test "$p" = "$f" || exit 14; fi
done
t=$(mktemp "$d/.pandora.XXXXXXXX")
trap 'rm -f "$t"' EXIT
cat >"$t" <<'CONF'
` + reloadSettings + `CONF
if test -e "$f" || test -L "$f"; then
  safe "$f"
  test -f "$f" && cmp -s "$t" "$f" || exit 15
else
  ln -T "$t" "$f"
fi
`

func (s Systemctl) reloadStatus(ctx context.Context) (map[string]string, error) {
	bin := s.Bin
	if bin == "" {
		bin = "systemctl"
	}
	out, err := exec.CommandContext(ctx, bin, "show", "--all", "-p", "FragmentPath,DropInPaths,CanReload,NotifyAccess,NeedDaemonReload,ExecReload,ExecStop", MainUnit).Output()
	if err != nil {
		return nil, err
	}
	props := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			props[k] = v
		}
	}
	return props, nil
}

func reloadReady(p map[string]string) bool {
	return p["CanReload"] == "yes" && p["NotifyAccess"] == "main" && p["NeedDaemonReload"] == "no" &&
		strings.Contains(p["ExecReload"], "argv[]="+DefaultBinPath+" reload ;") && strings.Count(p["ExecReload"], "argv[]=") == 1 && p["ExecStop"] != ""
}

// PrepareReload 在换装之前确认运行中的服务能交接。自定义单元只读，不能
// 自动处理时显式报错，不把一次不支持的交接变成又一次断流。
func (s Systemctl) PrepareReload(ctx context.Context, unit string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	const manual = "请用 systemctl cat pandora-native 核对新版 NotifyAccess、ExecReload、ExecStop，执行 systemctl daemon-reload"
	if unit != MainUnit {
		return fmt.Errorf("非标准服务；%s", manual)
	}
	if fi, err := os.Lstat(DefaultStateParent + "/reload.sock"); err != nil || fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("主进程没有 reload.sock；%s 后在维护窗口重启服务", manual)
	}
	p, err := s.reloadStatus(ctx)
	if err != nil {
		return fmt.Errorf("读取服务属性失败：%w；%s", err, manual)
	}
	if reloadReady(p) {
		return nil
	}
	drop, ok := p["DropInPaths"]
	if !ok || p["FragmentPath"] != unitFile || (drop != "" && drop != reloadConf) {
		return fmt.Errorf("自定义服务或 drop-in；%s", manual)
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/systemd-run", "--quiet", "--wait", "--pipe", "--collect",
		"-p", "Type=exec", "-p", "ProtectSystem=strict", "-p", "ReadWritePaths=/etc/systemd/system",
		"-p", "PrivateNetwork=yes", "-p", "PrivateDevices=yes", "-p", "ProtectHome=yes", "-p", "NoNewPrivileges=yes",
		"-p", "CapabilityBoundingSet=", "-p", "RuntimeMaxSec=15s", "/bin/sh", "-s")
	cmd.Stdin = strings.NewReader(installReload)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("无法安装热升级配置（检查系统 D-Bus、systemd-run、单元属主及权限）：%w %.120s；%s", err, out, manual)
	}
	bin := s.Bin
	if bin == "" {
		bin = "systemctl"
	}
	if err := exec.CommandContext(ctx, bin, "daemon-reload").Run(); err != nil {
		return fmt.Errorf("重载单元失败：%w；%s", err, manual)
	}
	p, err = s.reloadStatus(ctx)
	if err != nil || p["FragmentPath"] != unitFile || p["DropInPaths"] != reloadConf || !reloadReady(p) {
		return fmt.Errorf("热升级配置未生效；%s", manual)
	}
	return nil
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/panel"
)

// addPanelDeps 是 add-panel 碰到系统的几处，测试里替换。
type addPanelDeps struct {
	enroll func(context.Context, panel.EnrollOptions) (*panel.Identity, error)
	isRoot func() bool
	// serviceUser 查服务用户（pandora）的 uid、gid：身份目录要归它，服务才读写得了。
	serviceUser func() (uid, gid int, err error)
	chown       func(path string, uid, gid int) error
}

func realAddPanelDeps() addPanelDeps {
	return addPanelDeps{
		enroll: panel.Enroll,
		isRoot: func() bool { return os.Geteuid() == 0 },
		serviceUser: func() (int, int, error) {
			u, err := user.Lookup("pandora")
			if err != nil {
				return 0, 0, err
			}
			uid, err := strconv.Atoi(u.Uid)
			if err != nil {
				return 0, 0, err
			}
			gid, err := strconv.Atoi(u.Gid)
			if err != nil {
				return 0, 0, err
			}
			return uid, gid, nil
		},
		chown: os.Chown,
	}
}

// addPanelCommand 把本机再接入一个面板：用一次性令牌 enroll 出这个面板的身份，并在配置目录的 panels.d/ 里
// 写一份 <名字>.json。重启 pandora-native 之后生效；主面板与别的面板的配置、身份、缓存都不动。
//
// 要以 root 运行（要写 /etc/pandora-native/panels.d，并把身份目录交给 pandora 用户）；令牌和 enroll 一样
// 只从文件或标准输入读。
func addPanelCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	return runAddPanel(args, stdin, stdout, realAddPanelDeps())
}

// addPanelUsage 是 add-panel --help 的说明。面板之间互信（用户 2026-11-30 定），这一段与 release/README.md「多面板」一节同口径。
const addPanelUsage = `用法：pandora-native add-panel --name <名> --panel <host:port> --ca-sha256 sha256:<hex> (--token-file <文件> | --token-stdin)

把本机再接入一个面板（以 root 运行；重启 pandora-native 后生效）。

注意：同一台机器上的面板彼此互信，不做隔离。加进来的面板与主面板一样，能改这台机器整机的防御规则与开关
（作用于所有面板的用户与连接），也能让本机按它下发的配置申请入站证书。只加你信任的面板。

参数：
`

func runAddPanel(args []string, stdin io.Reader, stdout io.Writer, deps addPanelDeps) error {
	flags := flag.NewFlagSet("add-panel", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	name := flags.String("name", "", "这个面板的短名（小写字母、数字、连字符）")
	panelAddr := flags.String("panel", "", "面板节点通道 host:port")
	channels := flags.String("channel", "", "备用通道 ws=<host:port>,https=<host:port>")
	caSHA := flags.String("ca-sha256", "", "面板 CA 指纹（sha256:<hex>，安装命令给的）")
	tokenFile := flags.String("token-file", "", "从这个文件读一次性接入令牌")
	tokenStdin := flags.Bool("token-stdin", false, "从标准输入读一次性接入令牌")
	configPath := flags.String("config", defaultConfigPath, "配置文件路径（panels.d/ 在它同目录）")
	identityDir := flags.String("identity-dir", "", "身份目录（缺省 <cache_dir>/panels/<名字>/identity）")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, addPanelUsage)
			flags.SetOutput(stdout)
			flags.PrintDefaults()
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("多余的参数：%v", flags.Args())
	}
	entry := panelEntry{Name: strings.TrimSpace(*name), Address: strings.TrimSpace(*panelAddr), Channels: strings.TrimSpace(*channels), IdentityDir: strings.TrimSpace(*identityDir)}
	if entry.Name == "" || entry.Address == "" || strings.TrimSpace(*caSHA) == "" {
		return errors.New("--name、--panel 与 --ca-sha256 必填")
	}
	if err := entry.validate(); err != nil {
		return err
	}
	chs, _ := panel.ParseChannels(entry.Channels)
	token, err := readToken(*tokenFile, *tokenStdin, stdin)
	if err != nil {
		return err
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return fmt.Errorf("读取配置失败: %w", err)
	}
	for _, existing := range cfg.Panels {
		if existing.Name == entry.Name {
			return fmt.Errorf("面板名 %q 已经存在（配置里已有这个面板）", entry.Name)
		}
	}
	if entry.IdentityDir == "" {
		entry.IdentityDir = filepath.Join(panelStateDir(cfg.stateDir(), entry.Name), "identity")
	}
	// 身份目录不能和任何已有面板的相同，否则两个面板会共用（并互相覆盖）一个身份。
	probe := *cfg
	probe.Panels = append(append([]panelEntry(nil), cfg.Panels...), entry)
	if err := probe.validatePanels(); err != nil {
		return err
	}
	if !deps.isRoot() {
		return errors.New("add-panel 要以 root 运行：它写配置目录，并把身份目录交给 pandora 用户")
	}
	uid, gid, err := deps.serviceUser()
	if err != nil {
		return fmt.Errorf("找不到服务用户 pandora（身份目录要归它，服务才读写得了）: %w", err)
	}
	dropin := filepath.Join(filepath.Dir(*configPath), panelDropinDir, entry.Name+".json")
	if _, err := os.Stat(dropin); err == nil {
		return fmt.Errorf("%s 已存在：这个面板名已经接入过，先确认再删掉那个文件", dropin)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	id, err := deps.enroll(ctx, panel.EnrollOptions{
		Panel: entry.Address, Channels: chs, CAFingerprint: *caSHA, Token: token, Dir: entry.IdentityDir,
		AgentVersion: buildVersion, Host: panel.CollectHostInfo(),
	})
	if err != nil {
		return err
	}
	// 默认的身份目录建在 <cache_dir>/panels/<名字>/ 下：enroll 以 root 建出来的这几层目录都交给 pandora，
	// 服务才进得去、能在里面写缓存与证书。身份目录是自己指定在别处时，只动它自己那一棵，不碰它的上级。
	stop := entry.IdentityDir
	panelsRoot := filepath.Join(cfg.stateDir(), "panels")
	if rel, err := filepath.Rel(panelsRoot, entry.IdentityDir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		stop = panelsRoot
	}
	if err := chownTree(deps.chown, stop, entry.IdentityDir, uid, gid); err != nil {
		return fmt.Errorf("已 enroll（server id %s），但把身份目录交给 pandora 失败: %w", id.ServerID(), err)
	}

	body, err := json.MarshalIndent(struct {
		Address     string `json:"address"`
		Channels    string `json:"channels,omitempty"`
		IdentityDir string `json:"identity_dir"`
	}{entry.Address, entry.Channels, entry.IdentityDir}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeDropin(dropin, append(body, '\n'), gid, deps.chown); err != nil {
		return fmt.Errorf("已 enroll（server id %s），但写 %s 失败: %w\n手工把下面的内容存成这个文件即可：\n%s", id.ServerID(), dropin, err, body)
	}
	fmt.Fprintf(stdout, "added panel %s\n  server id: %s\n  identity: %s\n  config: %s\n  certificate expires: %s\n重启 pandora-native 后生效：systemctl restart pandora-native\n",
		entry.Name, id.ServerID(), id.Dir(), dropin, id.NotAfter().UTC().Format(time.RFC3339))
	return nil
}

// chownTree 把 identityDir 及其上直到 stop（含）的目录、以及身份目录里的文件都改成 uid:gid。
func chownTree(chown func(string, int, int) error, stop, identityDir string, uid, gid int) error {
	for dir := identityDir; ; dir = filepath.Dir(dir) {
		if err := chown(dir, uid, gid); err != nil {
			return err
		}
		if dir == stop || dir == filepath.Dir(dir) {
			break
		}
	}
	return filepath.WalkDir(identityDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return chown(path, uid, gid)
	})
}

// writeDropin 原子地写抽屉文件：先写同目录的临时文件再改名，属主 root、属组 gid，0640。
func writeDropin(path string, body []byte, gid int, chown func(string, int, int) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".panel-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(name, 0o640); err != nil {
		cleanup()
		return err
	}
	if err := chown(name, 0, gid); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

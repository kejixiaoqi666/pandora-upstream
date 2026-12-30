// pandora-native 是 Pandora 的自研节点端（module 沿用旧名 aegispanel/nodeagent）。
//
//   - Pandora NativeCore 负责协议、传输、路由和统计，是唯一的数据面
//   - 流量按用户在连接层统计，TCP 与 UDP 都计入
//   - 一台服务器一个进程、一个身份、一条到面板的 gRPC 会话（mTLS），名下多个节点（入站），
//     节点列表与配置都由面板下发
//   - 一个进程也可以同时接入多个面板（多机场共用一台服务器，见 panels.go）：每个面板有自己的
//     身份、会话、缓存、证书和流量账，共用同一个内核与端口登记表
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/aegispanel/nodeagent/core"
	nativekernel "github.com/aegispanel/nodeagent/kernel"
	"github.com/aegispanel/nodeagent/node"
	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/v6core"
)

type config struct {
	// LogLevel: debug / info / warn / error
	LogLevel string `json:"log_level"`
	// CacheDir 是状态目录：落盘缓存（各节点最后一份装上的配置与名单）放在
	// <cache_dir>/nodes/ 下。缺省 /var/lib/pandora-native，与 systemd 单元的 StateDirectory 一致。
	CacheDir string `json:"cache_dir"`
	Panel    struct {
		// Address 是面板节点通道的 host:port（只给 host 时补缺省端口 9443）。
		Address string `json:"address"`
		// Channels 是备用通道串 `ws=<host:port>,https=<host:port>`（可写 wscdn= 表示 WebSocket 经 CDN），
		// 空即只有 gRPC；见 panel.ParseChannels。
		Channels string `json:"channels"`
		// IdentityDir 是 enroll 写下的身份目录（ca.pem、cert.pem、key.pem、server_id）。
		// 续期要原地换证书，所以必须在服务可写的路径里（缺省在 StateDirectory 下）。
		IdentityDir string `json:"identity_dir"`
	} `json:"panel"`
	// Runtime 是可选的连接回收、停机排空与内存上限调优，见 runtime_tuning.go。
	Runtime runtimeTuning `json:"runtime"`
	// Upgrade 是在线升级的可选设置，见 upgrade_cmd.go。
	Upgrade upgradeConfig `json:"upgrade"`
	// ACME 是自动申请入站证书的可选设置，见 acme_config.go；生产上不写。
	ACME acmeConfig `json:"acme"`
	// V6Workers 是可选的 V6 多核 worker 配置（空串=默认单核保守策略，"auto"，或 1..64）。
	V6Workers string `json:"v6_workers"`
	// V6PinWorkers 是可选的 V6 多核 worker 绑核开关（仅在启用多核时生效）。
	V6PinWorkers *bool `json:"v6_pin_workers"`
	// Panels 是除主面板（panel 段）之外再接入的面板，见 panels.go。加载时 panels.d/ 抽屉里的也并进来。
	Panels []panelEntry `json:"panels"`
}

// buildVersion is injected by the release builder and intentionally defaults
// to dev for local builds.
var buildVersion = "dev"

// enrollCommand 是首次接入：一次性令牌 + 本机生成的 CSR 换客户端证书，写进身份目录。
//
// 令牌只从文件或标准输入读，不收命令行参数：argv 对本机所有用户可见（ps、/proc），
// 也会留在 shell 历史里。
func enrollCommand(args []string, stdin io.Reader) error {
	fs := flag.NewFlagSet("enroll", flag.ContinueOnError)
	panelAddr := fs.String("panel", "", "面板节点通道 host:port")
	channels := fs.String("channel", "", "备用通道 ws=<host:port>,https=<host:port>（gRPC 连不上时改走它们；面板明确拒绝时不换通道再试）")
	caSHA := fs.String("ca-sha256", "", "面板 CA 指纹（sha256:<hex>，安装命令给的）")
	tokenFile := fs.String("token-file", "", "从这个文件读一次性接入令牌")
	tokenStdin := fs.Bool("token-stdin", false, "从标准输入读一次性接入令牌")
	identityDir := fs.String("identity-dir", panel.DefaultIdentityDir, "身份目录")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("多余的参数：%v", fs.Args())
	}
	if *panelAddr == "" || *caSHA == "" {
		return errors.New("--panel 与 --ca-sha256 必填")
	}
	chs, err := panel.ParseChannels(*channels)
	if err != nil {
		return fmt.Errorf("--channel: %w", err)
	}
	token, err := readToken(*tokenFile, *tokenStdin, stdin)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	id, err := panel.Enroll(ctx, panel.EnrollOptions{
		Panel: *panelAddr, Channels: chs, CAFingerprint: *caSHA, Token: token, Dir: *identityDir,
		AgentVersion: buildVersion, Host: panel.CollectHostInfo(),
	})
	if err != nil {
		return err
	}
	fmt.Printf("enrolled\n  server id: %s\n  identity: %s\n  certificate expires: %s\n",
		id.ServerID(), id.Dir(), id.NotAfter().UTC().Format(time.RFC3339))
	return nil
}

// readToken 从 --token-file 或 --token-stdin 取令牌，二者必须且只能给一个。
func readToken(file string, fromStdin bool, stdin io.Reader) (string, error) {
	switch {
	case file != "" && fromStdin:
		return "", errors.New("--token-file 与 --token-stdin 只能给一个")
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return nonEmptyToken(string(raw))
	case fromStdin:
		line, err := bufio.NewReader(io.LimitReader(stdin, 4096)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return nonEmptyToken(line)
	default:
		return "", errors.New("需要 --token-file 或 --token-stdin（令牌不收命令行参数）")
	}
}

func nonEmptyToken(raw string) (string, error) {
	token := strings.TrimSpace(raw)
	if token == "" {
		return "", errors.New("接入令牌为空")
	}
	return token, nil
}

func validateInstallCommand(args []string) error {
	fs := flag.NewFlagSet("validate-install", flag.ContinueOnError)
	configPath := fs.String("config", defaultConfigPath, "config file")
	identityDir := fs.String("identity-dir", "", "身份目录（缺省取配置里的 panel.identity_dir）")
	unitPath := fs.String("unit", "", "systemd unit file")
	// 安装脚本在接入面板之前用：接入会用掉令牌、作废这台机器原来的身份，配置要在那之前就确认这一版认得
	configOnly := fs.Bool("config-only", false, "只校验配置（不看身份与单元）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *unitPath == "" && !*configOnly {
		return fmt.Errorf("unit is required")
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return fmt.Errorf("config validation failed: %w", err)
	}
	if *configOnly {
		fmt.Println("install validation passed: config")
		return nil
	}
	dir := *identityDir
	if dir == "" {
		dir = cfg.identityDir()
	}
	if _, err := panel.LoadIdentity(dir); err != nil {
		return fmt.Errorf("identity validation failed: %w", err)
	}
	unit, err := os.ReadFile(*unitPath)
	if err != nil {
		return fmt.Errorf("unit validation failed: %w", err)
	}
	unitText := string(unit)
	directives := map[string]string{}
	for _, line := range strings.Split(unitText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		// systemd 的后出现者胜；这里保留最后一次赋值。
		directives[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	for key, want := range map[string]string{"User": "pandora", "Group": "pandora"} {
		if directives[key] != want {
			return fmt.Errorf("unit validation failed: missing %s=%s", key, want)
		}
	}
	// systemd 的布尔指令接受 1/yes/true/on，行为完全一样，别只认其中一种写法。
	switch strings.ToLower(directives["NoNewPrivileges"]) {
	case "1", "yes", "true", "on":
	default:
		return fmt.Errorf("unit validation failed: missing NoNewPrivileges=true")
	}
	if directives["ExecStart"] == "" {
		return fmt.Errorf("unit validation failed: missing ExecStart=")
	}
	if strings.Contains(unitText, "--token") {
		return fmt.Errorf("unit validation failed: token in ExecStart")
	}
	fmt.Println("install validation passed: config identity unit")
	return nil
}

const defaultConfigPath = "/etc/pandora-native/config.json"

// defenseConfigPath 是防御层本地配置文件，与 config.json 同目录；空串表示不监视（测试）。
var defenseConfigPath string

// accessConfigPath 是访问留证本地配置，与 config.json 同目录；空串表示不留证（测试）。
var accessConfigPath string

// daemonFlags 是守护进程（不带子命令）的命令行。
type daemonFlags struct {
	config                                      string
	version, capabilities, selfCheck, buildInfo bool
	v6Bin                                       string
	v6Workers                                   string
	v6PinWorkers                                bool
	v6PinPtr                                    *bool
}

// parseDaemonFlags 解析不带子命令的命令行；出错时说明已写到 out，调用方只管退出码。
func parseDaemonFlags(args []string, out io.Writer) (daemonFlags, error) {
	var f daemonFlags
	fs := flag.NewFlagSet("pandora-native", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&f.config, "c", defaultConfigPath, "配置文件路径")
	fs.BoolVar(&f.version, "version", false, "打印版本并退出")
	fs.BoolVar(&f.capabilities, "capabilities", false, "打印 NativeCore 能力矩阵并退出")
	fs.BoolVar(&f.selfCheck, "self-check", false, "check native capability registry")
	fs.StringVar(&f.v6Bin, "v6-bin", "", "V6 rn_server_bin 路径")
	fs.StringVar(&f.v6Workers, "v6-workers", "", "V6 多核 worker 配置（auto 或 1..64）")
	fs.BoolVar(&f.v6PinWorkers, "v6-pin-workers", false, "V6 多核 worker 是否绑核")
	fs.BoolVar(&f.buildInfo, "build-info", false, "打印版本、与可用的 DNS-01 托管商并退出")
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "v6-pin-workers" {
			v := f.v6PinWorkers
			f.v6PinPtr = &v
		}
	})
	// 位置参数原来被忽略：`pandora-native version` 会照缺省配置起一个完整的节点进程，和正在跑的主进程
	// 抢同一个身份、同一个状态目录（12-20 生产，起因是有人这样查版本）。
	if fs.NArg() > 0 {
		err := fmt.Errorf("不认识的子命令或多余的参数：%v", fs.Args())
		fmt.Fprintf(out, "%v\n查版本用 -version；不带参数才是启动节点\n", err)
		return f, err
	}
	return f, nil
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "reload" {
		if err := requestReload(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "enroll" {
		if err := enrollCommand(os.Args[2:], os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, "enroll failed:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "upgrade-apply" {
		if err := upgradeApplyCommand(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "upgrade-apply failed:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "defense-apply" {
		if err := defenseApplyCommand(os.Args[2:], os.Geteuid, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "defense-apply failed:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "net-tune" {
		if err := netTuneCommand(os.Args[2:], os.Geteuid, os.Stdout, "", execRunner); err != nil {
			fmt.Fprintln(os.Stderr, "net-tune failed:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "net-restore" {
		if err := netRestoreCommand(os.Args[2:], os.Geteuid, os.Stdout, ""); err != nil {
			fmt.Fprintln(os.Stderr, "net-restore failed:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "add-panel" {
		if err := addPanelCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "add-panel failed:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "validate-install" {
		if err := validateInstallCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "install validation failed:", err)
			os.Exit(1)
		}
		return
	}

	f, err := parseDaemonFlags(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	path := f.config
	if f.version {
		fmt.Println(buildVersion)
		return
	}
	if f.buildInfo {
		if err := printBuildInfo(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "打印构建信息失败:", err)
			os.Exit(1)
		}
		return
	}
	v6Bin := resolveV6Bin(f.v6Bin)
	if f.capabilities {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		var report any = nativekernel.BuildNativeCapabilityReport()
		if v6Bin != "" {
			protos := []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria2", "tuic", "anytls", "socks", "http", "naive", "shadowtls", "mieru", "juicity", "hy3", "fless", "fraw", "tsubasa"}
			caps := make([]nativekernel.Capability, 0, len(protos))
			for _, p := range protos {
				caps = append(caps, nativekernel.Capability{Protocol: p, Status: "supported"})
			}
			report = struct {
				Kernel       string                    `json:"kernel"`
				Features     []string                  `json:"features"`
				Capabilities []nativekernel.Capability `json:"capabilities"`
			}{Kernel: "rattle-v6", Features: v6SessionFeatures(nil), Capabilities: caps}
		}
		if err := enc.Encode(report); err != nil {
			fmt.Fprintln(os.Stderr, "打印能力矩阵失败:", err)
			os.Exit(1)
		}
		return
	}
	if f.selfCheck {
		if v6Bin != "" {
			if err := v6SelfCheck(v6Bin); err != nil {
				fmt.Fprintln(os.Stderr, "v6 self-check failed:", err)
				os.Exit(1)
			}
			return
		}
		report := nativekernel.NativeSelfCheck()
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintln(os.Stderr, "self-check output failed:", err)
			os.Exit(1)
		}
		if report.Status != "ok" {
			os.Exit(1)
		}
		return
	}

	cfg, err := loadConfig(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取配置失败:", err)
		os.Exit(1)
	}
	log := installLogger(cfg.LogLevel, os.Stdout)
	defenseConfigPath = filepath.Join(filepath.Dir(path), "defense.json")
	accessConfigPath = filepath.Join(filepath.Dir(path), "access.json")
	cfg.Runtime.apply(log)
	_, handoff := os.LookupEnv(inheritKey) // 在 run 的 inheritListeners 清掉它之前看
	// 标准安装的状态目录上已经有主进程（它占着热升级入口）时不起第二个：两个进程共用一个身份会让
	// 面板会话来回断，以 root 起的那个还会留下 pandora 用户读写不了的状态文件。交接出来的新进程不算。
	if !handoff && filepath.Clean(cfg.stateDir()) == node.DefaultCacheDir && reloadClaimed(reloadPath) {
		fmt.Fprintln(os.Stderr, "已有一个 pandora-native 主进程在用 "+node.DefaultCacheDir+"，不再起第二个；查版本用 -version")
		os.Exit(1)
	}
	health := openProcessHealth(filepath.Join(cfg.stateDir(), processDirName), time.Now, hostBootTime(), handoff, log)
	if v6Bin != "" {
		err = runV6(cfg, v6Bin, f.v6Workers, f.v6PinPtr, log)
	} else {
		err = run(cfg, log, health)
	}
	if errors.Is(err, errRetired) {
		return
	}
	if handoff && err != nil {
		recordHandoverFailure(err, true)
	}
	health.Exit(err)
	if err != nil {
		log.Error(err.Error())
		os.Exit(1)
	}
}

// run 是守护进程：读身份、起内核、按落盘缓存冷启动、连面板，收到 SIGTERM 后按序收尾。
//
// 接入多个面板时，每个面板各有身份、node.Server、会话与证书管理，共用同一个内核；只接一个面板
// （绝大多数部署）时与多面板支持加入之前的行为完全一致：Server 直接用内核，没有 tag 前缀，日志不带 panel 字段。
func run(cfg *config, log *slog.Logger, health *processHealth) error {
	started := time.Now() // 热交接的总期限从这里算：旧进程的控制通道期限在拉起本进程之前就开始计时
	peer, err := inheritListeners()
	if err != nil {
		return err
	}
	tenants, err := loadTenantIdentities(cfg.panelSpecs(), log)
	if err != nil {
		return err
	}
	multi := len(tenants) > 1

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 防御层本地配置（总开关、分级状态、上限）：文件不存在用缺省，坏文件保留上一份有效配置。
	if defenseConfigPath != "" {
		go nativekernel.WatchDefenseConfig(ctx, defenseConfigPath, 15*time.Second, log)
	}

	// 进程日志交给 NativeCore：逐连接的失败（限频、脱敏）与节点其余日志落在同一条流里。
	kernel := nativekernel.NewNativeCoreWithLogger(nil, log)
	if err := kernel.Start(ctx); err != nil {
		return fmt.Errorf("启动内核失败: %w", err)
	}
	defer kernel.Close()
	stopAccess := startAccess(ctx, kernel, cfg, log)
	defer stopAccess()
	// 内核层防火墙助手的节点侧：本机配置 kernel_fw.enabled 没打开时每一轮只是一次原子读，什么都不写。
	go kernel.RunKernelFirewall(ctx, log)
	if multi {
		log.Info("内核已启动", "kernel", kernel.Type(), "version", buildVersion, "panels", len(tenants))
	} else {
		log.Info("内核已启动", "kernel", kernel.Type(), "version", buildVersion, "server", tenants[0].identity.ServerID())
	}

	for i, t := range tenants {
		t.log = log
		if multi {
			t.log = log.With("panel_name", t.spec.Name)
			t.view = core.NewScopedCore(kernel, core.TagScopePrefix(t.identity.ServerID()))
			log.Info("接入面板", "panel_name", t.spec.Name, "address", t.spec.Address, "server", t.identity.ServerID())
		}
		// 证书管理要在冷启动装第一个入站之前就位：读盘的证书冷启动即可用，acme 入站不必等联网。
		// 建不起来（落盘目录不可写等）不拦整个进程：手填证书与不用证书的节点照常服务，acme 节点报 cert_pending。
		// lego 的日志是全局的，只让第一个管理器接管。
		mgr, err := newCertManagerAt(cfg, t.log, t.spec.acmeDir(), i > 0)
		if err != nil {
			t.log.Error("自动申请证书不可用，acme 节点将一直等待证书", "dir", t.spec.acmeDir(), "err", err)
			continue
		}
		t.certs = mgr
		go mgr.Run(ctx)
	}
	if src := certSourceFor(tenants); src != nil {
		kernel.SetCertSource(src)
	}

	binSHA := binarySHA256()
	env := currentUpgradeEnv()
	// 热交接时旧进程就是父进程。通道关闭到它真正退出之间，仍不能再交接。
	parent, inherited := os.Getppid(), peer != nil
	upgrader := newUpgrader(cfg, env, binSHA, func() bool {
		return kernel.Draining() || (inherited && parent > 1 && os.Getppid() == parent)
	}, log)
	for _, t := range tenants {
		// 在线升级会替换二进制并重启整个进程，影响所有面板：只许主面板触发，别的面板不声明 upgrade_v1。
		var up node.Upgrader
		if t.spec.Primary {
			up = upgrader
		}
		var nodeCerts node.CertManager
		if t.certs != nil {
			nodeCerts = t.certs
		}
		t.srv = node.New(node.Options{
			ServerID: t.identity.ServerID(), Kernel: kernelFor(kernel, t.view), Logger: t.log,
			CacheDir: t.spec.StateDir, Upgrader: up, Certs: nodeCerts,
		})
		if err := t.srv.SetDrainDir(t.drainDir()); err != nil {
			return fmt.Errorf("面板 %s 尾流量目录: %w", t.spec.Name, err)
		}
		scope := ""
		if t.view != nil {
			scope = t.view.Prefix()
		}
		kernel.SetMeter(scope, t.drainDir())
		// 先用落盘缓存把上次的节点装起来：面板不可达也照常服务，第一条 Hello 就带着这些版本。
		// 各面板依次装，同机端口冲突时赢家固定（主面板在前，其余按配置顺序）。
		t.srv.Start()
	}

	if peer != nil {
		if err := peer.ready(tenants, kernel); err != nil {
			return err
		}
	}
	for {
		// 交接出来的新进程连上各面板的期限（几个面板共用一个，启动用掉的时间也算在里面）
		var handoverBy time.Time
		if peer != nil {
			handoverBy = started.Add(handoverWithin)
		}
		loopCtx, loopCancel := context.WithCancel(ctx)
		// 会话比主循环活得久：关停时主循环先停，最后一轮流量还要经会话交给面板。
		sessCtx, sessCancel := context.WithCancel(context.Background())
		stopLoops := func() { loopCancel(); sessCancel() }
		var targets []shutdownTarget
		var startLoops []func()
		for _, t := range tenants {
			var up node.Upgrader
			if t.spec.Primary {
				up = upgrader
			}
			sess, err := panel.NewSession(panel.SessionOptions{
				Address: t.spec.Address, Channels: t.spec.Channels, PolicyFile: t.spec.policyFile(),
				Identity: t.identity, AgentVersion: buildVersion,
				BinarySHA256: binSHA, BuildSerial: env.serial, LastUpgrade: t.srv.LastUpgrade,
				Features: sessionFeatures(up), Applied: t.srv.Applied, RuleSets: t.srv.RuleSetsHave, Logger: t.log,
				Process: health.Hello, HandoverWithin: untilHandover(handoverBy),
			})
			if err != nil {
				if !multi || peer != nil {
					stopLoops()
					return err
				}
				t.log.Error("建立面板会话失败，这个面板不上线", "err", err)
				continue
			}
			t.sessDone = make(chan struct{})
			go func() {
				defer close(t.sessDone)
				// Tombstone 之后不再重连；节点端已停掉全部代理服务并清掉缓存（Server.stopAllForTombstone）。
				_ = sess.Run(sessCtx)
			}()
			var first panel.Event
			if peer != nil {
				select {
				case first = <-sess.Events():
					if first.Kind != panel.EventWelcome {
						stopLoops()
						return fmt.Errorf("新进程连面板 %s 的第一个事件不是 Welcome（%d）：%s", t.spec.Name, first.Kind, sess.HandoverReport())
					}
				case <-time.After(time.Until(handoverBy)):
					report := sess.HandoverReport()
					stopLoops()
					return fmt.Errorf("新进程启动后 %s 内没连上面板 %s：%s", handoverWithin, t.spec.Name, report)
				}
			}
			t.loopDone = make(chan struct{})
			startLoops = append(startLoops, func() {
				defer close(t.loopDone)
				if first.Welcome != nil {
					t.srv.RunWelcomed(loopCtx, sess, first)
				} else {
					t.srv.Run(loopCtx, sess)
				}
			})
			targets = append(targets, shutdownTarget{name: t.spec.Name, srv: t.srv, loopDone: t.loopDone, view: t.view})
		}
		if len(targets) == 0 {
			stopLoops()
			return errors.New("没有一个面板的会话建得起来")
		}
		// 所有面板完成握手才允许主面板确认升级，避免一部分面板先写缓存。
		if peer != nil {
			if err := peer.activate(ctx, kernel); err != nil {
				stopLoops()
				return err
			}
		}
		for _, start := range startLoops {
			go start()
		}

		request := waitReload(ctx, env, log)
		if request != nil {
			loopCancel()
			for _, target := range targets {
				<-target.loopDone
			}
			err := replaceProcess(ctx, tenants, kernel, func() {
				sessCancel()
				for _, t := range tenants {
					if t.sessDone != nil {
						<-t.sessDone
					}
				}
			}, request)
			if errors.Is(err, errRetired) {
				return err
			}
			log.Error("热升级取消，继续运行原版本", "err", err)
			recordHandoverFailure(err, false)
			health.Rearm()
			fmt.Fprintln(request, err)
			request.Close()
			sessCancel()
			for _, t := range tenants {
				if t.sessDone != nil {
					<-t.sessDone
				}
			}
			peer = nil
			continue
		}
		log.Info("收到退出信号，正在收尾")
		loopCancel()
		shutdownTenants(log, kernel, targets)
		sessCancel()
		deadline := time.After(2 * time.Second)
		for _, t := range tenants {
			if t.sessDone == nil {
				continue
			}
			select {
			case <-t.sessDone:
			case <-deadline:
			}
		}
		return nil
	}
}

// handoverWithin 是热交接里新进程从启动到连上面板的期限。各层要一层套一层（TestHandoverTimeoutsNest）：
// 启动后剩下的时间交给会话（panel.SessionOptions.HandoverWithin），单次建流是它的 1/4，期限内至少试三次、换到备用通道；
// 它要比两边控制通道的期限 handoverControlTimeout（已发布的旧版同为 30 秒，交接时旧进程是旧版，在拉起新进程之前就开始计时）
// 留出 handoverCommitMargin 给拉起进程与拿到 Welcome 之后的提交；控制通道期限小于 `pandora-native reload` 的等待 reloadWait，
// 再小于 systemd 给 ExecReload 的缺省上限 90 秒；升级助手调 systemctl reload 不另设上限（助手单元 TimeoutStartSec=600）。
const (
	handoverWithin       = 25 * time.Second
	handoverCommitMargin = 5 * time.Second
)

// untilHandover 是交给会话的交接期限：不在交接（by 为零值）时为 0。
func untilHandover(by time.Time) time.Duration {
	if by.IsZero() {
		return 0
	}
	return max(time.Until(by), time.Millisecond)
}

// binarySHA256 是本进程二进制的 SHA-256（Hello 里自报，面板据此提示版本不一致）；读不到返回空串。
func binarySHA256() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	f, err := os.Open(exe)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// trafficDrainer 是内核「先关停、再交出最后一轮流量」的可选契约（NativeCore 实现）。
type trafficDrainer interface {
	CloseAndDrainTraffic() (map[string][]core.UserTraffic, error)
}

func (c *config) stateDir() string {
	if c == nil || strings.TrimSpace(c.CacheDir) == "" {
		return node.DefaultCacheDir
	}
	return c.CacheDir
}

func (c *config) identityDir() string {
	if c == nil || strings.TrimSpace(c.Panel.IdentityDir) == "" {
		return panel.DefaultIdentityDir
	}
	return c.Panel.IdentityDir
}

func loadConfig(path string) (*config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // 配置项拼错要立刻报错，而不是静默用默认值
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	if _, _, err := panel.PanelHost(cfg.Panel.Address); err != nil {
		return nil, fmt.Errorf("panel.address: %w", err)
	}
	if _, err := panel.ParseChannels(cfg.Panel.Channels); err != nil {
		return nil, fmt.Errorf("panel.channels: %w", err)
	}
	if err := cfg.Runtime.validate(); err != nil {
		return nil, err
	}
	if err := cfg.ACME.validate(); err != nil {
		return nil, err
	}
	if _, err := v6core.ParseWorkersSpec(cfg.V6Workers); err != nil {
		return nil, fmt.Errorf("v6_workers: %w", err)
	}
	dropins, err := loadPanelDropins(filepath.Join(filepath.Dir(path), panelDropinDir))
	if err != nil {
		return nil, err
	}
	cfg.Panels = append(cfg.Panels, dropins...)
	if err := cfg.validatePanels(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// installLogger 建进程日志并设为 slog 的默认 logger。
//
// 设默认不能省：内核里有几处不经注入 logger、直接用包级 slog 的日志（QUIC 缓冲偏小、
// 入站关闭超时、内核关停、转发 panic）。默认 logger 还是标准库那个时，它们走 Go 默认
// log 的「2026/10/09 00:16:51 WARN ...」格式、也不受 log_level 约束，按 level= 采集
// 会漏掉（10-09 VPC 复测）。设了之后标准库 log 包的输出也一并转进同一个 handler，按 WARN 记。
func installLogger(level string, w io.Writer) *slog.Logger {
	lv := slog.LevelInfo
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	}
	log := slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: lv}))
	slog.SetDefault(log)
	// 标准库 log 包转进来的输出（依赖库与 net/http 的「http: panic serving …」）缺省按
	// INFO 记，log_level=warn 时会被整条吞掉；按 WARN 记才和其他告警一起留下。
	slog.SetLogLoggerLevel(slog.LevelWarn)
	return log
}

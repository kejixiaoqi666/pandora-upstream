package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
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
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// EnvV6Bin 是单机灰度启用 V6 rn_server_bin 的可选环境变量（配合 systemd EnvironmentFile=-/etc/pandora-native/v6.env）。
// 命令行显式传入 -v6-bin 时优先级高于该环境变量；两者皆空时默认启动 Go NativeCore。
const EnvV6Bin = "PANDORA_V6_BIN"

func resolveV6Bin(cliFlag string) string {
	if v := strings.TrimSpace(cliFlag); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(EnvV6Bin))
}

// v6SessionFeatures 只声明 V6 编排层确实接线的能力；升级和访问留证按本机实现动态声明。
func v6SessionFeatures(up node.Upgrader) []string {
	features := []string{
		panel.FeatureUsersDelta,
		panel.FeatureCertACME,
		panel.FeatureHy2Hop,
		panel.FeatureProtoHY3,
		panel.FeatureProtoFless,
		panel.FeatureProtoFraw,
		panel.FeatureListenIP,
		panel.FeatureDefense,
	}
	if up != nil {
		features = append(features, panel.FeatureUpgrade, panel.FeatureRevert, panel.FeatureUpgradePreflight)
	}
	if accessFeatureOn() {
		features = append(features, panel.FeatureAccess)
	}
	return features
}

func v6SelfCheck(bin string) error {
	if strings.TrimSpace(bin) == "" {
		return fmt.Errorf("-v6-bin is empty")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := v6core.ProbeBinaryABI(ctx, bin); err != nil {
		return err
	}
	check := exec.CommandContext(ctx, bin, "--self-check")
	if output, err := check.CombinedOutput(); err != nil {
		return fmt.Errorf("v6 self-check failed: %s", strings.TrimSpace(string(output)))
	}
	return nil
}

func buildV6EngineOptions(cfg *config, bin string, log *slog.Logger, cliWorkers string, cliPin *bool) (v6core.Options, error) {
	var cfgWorkers string
	var cfgPin *bool
	var stateDir string
	if cfg != nil {
		cfgWorkers = cfg.V6Workers
		cfgPin = cfg.V6PinWorkers
		stateDir = cfg.stateDir()
	}
	workers, pin, pinSet, err := v6core.ResolveWorkersEnv(cfgWorkers, cfgPin, cliWorkers, cliPin)
	if err != nil {
		return v6core.Options{}, err
	}
	return v6core.Options{
		BinPath:       bin,
		StateDir:      stateDir,
		Logger:        log,
		ProbeABI:      true,
		ProbeABISet:   true,
		Workers:       workers,
		PinWorkers:    pin,
		PinWorkersSet: pinSet,
	}, nil
}

// initV6Tenant 先准备 node.Server 并建立面板会话；仅在会话建立成功后才启动落盘缓存入站，
// 避免多面板模式下建会失败遗留无人管理的缓存入站。
func initV6Tenant(
	t *tenant,
	engine core.Core,
	binSHA string,
	up node.Upgrader,
	process func() *nodev1.ProcessHealth,
	newSession func(panel.SessionOptions) (*panel.Session, error),
) (*panel.Session, error) {
	var nodeCerts node.CertManager
	if t.certs != nil {
		nodeCerts = t.certs
	}
	t.srv = node.New(node.Options{
		ServerID: t.identity.ServerID(),
		Kernel:   kernelFor(engine, t.view),
		Logger:   t.log,
		CacheDir: t.spec.StateDir,
		Upgrader: up,
		Certs:    nodeCerts,
	})
	if err := t.srv.SetDrainDir(t.drainDir()); err != nil {
		return nil, fmt.Errorf("面板 %s 尾流量目录: %w", t.spec.Name, err)
	}
	sess, err := newSession(panel.SessionOptions{
		Address:      t.spec.Address,
		Channels:     t.spec.Channels,
		PolicyFile:   t.spec.policyFile(),
		Identity:     t.identity,
		AgentVersion: buildVersion,
		BinarySHA256: binSHA,
		Features:     v6SessionFeatures(up),
		Applied:      t.srv.Applied,
		RuleSets:     t.srv.RuleSetsHave,
		Process:      process,
		Logger:       t.log,
	})
	if err != nil {
		return nil, err
	}
	t.srv.Start()
	return sess, nil
}

// v6ProcessHealth 读取由主流程维护的进程健康快照，避免 V6 分支绕过 Hello 的 process 字段。
// 主流程已经负责启动标记与退出记录，这里只提供并发安全的只读视图。
type v6ProcessHealth struct {
	path string
}

func (h v6ProcessHealth) Hello() *nodev1.ProcessHealth {
	out := &nodev1.ProcessHealth{}
	data, err := os.ReadFile(h.path)
	if err != nil {
		return out
	}
	var state processState
	if json.Unmarshal(data, &state) != nil {
		return out
	}
	cut := time.Now().Add(-exitWindow).Unix()
	out.StartedUnix = state.Started
	for _, at := range state.Exits {
		if at >= cut {
			out.UncleanExits_24H++
		}
	}
	if state.LastAt >= cut {
		out.LastExitUnix = state.LastAt
		out.LastExitReason = state.LastReason
		out.LastExitDetail = state.LastDetail
	}
	return out
}

func runV6(cfg *config, bin string, cliWorkers string, cliPin *bool, log *slog.Logger) error {
	opts, err := buildV6EngineOptions(cfg, bin, log, cliWorkers, cliPin)
	if err != nil {
		return fmt.Errorf("解析 V6 多核配置失败: %w", err)
	}
	engine := v6core.NewEngine(opts)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := engine.Start(ctx); err != nil {
		return fmt.Errorf("启动 V6 内核失败: %w", err)
	}
	v6core.WarmupDefenseLevels(bin)
	defer engine.Close()
	// V6 数据面由外部进程承载；NativeCore 仍负责本机 defense.json 的内核防火墙与访问留证。
	controlKernel := nativekernel.NewNativeCoreWithLogger(nil, log)
	if err := controlKernel.Start(ctx); err != nil {
		log.Warn("V6 本机防御辅助内核不可用，继续运行外部数据面", "err", err)
	} else {
		defer controlKernel.Close()
		if defenseConfigPath != "" {
			go nativekernel.WatchDefenseConfig(ctx, defenseConfigPath, 15*time.Second, log)
		}
		stopAccess := startAccess(ctx, controlKernel, cfg, log)
		defer stopAccess()
		go controlKernel.RunKernelFirewall(ctx, log)
	}
	tenants, err := loadTenantIdentities(cfg.panelSpecs(), log)
	if err != nil {
		return err
	}
	multi := len(tenants) > 1
	for i, tenant := range tenants {
		tenant.log = log
		if multi {
			tenant.log = log.With("panel_name", tenant.spec.Name)
			tenant.view = core.NewScopedCore(engine, core.TagScopePrefix(tenant.identity.ServerID()))
		}
		mgr, mgrErr := newCertManagerAt(cfg, tenant.log, tenant.spec.acmeDir(), i > 0)
		if mgrErr == nil {
			tenant.certs = mgr
			go mgr.Run(ctx)
		} else {
			tenant.log.Error("自动申请证书不可用，acme 节点将一直等待证书", "dir", tenant.spec.acmeDir(), "err", mgrErr)
		}
	}
	if src := certSourceFor(tenants); src != nil {
		engine.SetCertSource(src)
	}
	binSHA := binarySHA256()
	env := currentUpgradeEnv()
	upgrader := newUpgrader(cfg, env, binSHA, func() bool { return false }, log)
	process := v6ProcessHealth{path: filepath.Join(cfg.stateDir(), processDirName, "state.json")}
	sessCtx, sessCancel := context.WithCancel(context.Background())
	loopCtx, loopCancel := context.WithCancel(ctx)
	defer sessCancel()
	defer loopCancel()
	var targets []shutdownTarget
	for _, t := range tenants {
		var up node.Upgrader
		if t.spec.Primary {
			up = upgrader
		}
		sess, sessErr := initV6Tenant(t, engine, binSHA, up, process.Hello, panel.NewSession)
		if sessErr != nil {
			if !multi {
				return sessErr
			}
			t.log.Error("建立面板会话失败，这个面板不上线", "err", sessErr)
			continue
		}
		t.loopDone = make(chan struct{})
		go func(t *tenant, s *panel.Session) { defer close(t.loopDone); t.srv.Run(loopCtx, s) }(t, sess)
		t.sessDone = make(chan struct{})
		go func(s *panel.Session, done chan struct{}) { defer close(done); _ = s.Run(sessCtx) }(sess, t.sessDone)
		targets = append(targets, shutdownTarget{name: t.spec.Name, srv: t.srv, loopDone: t.loopDone, view: t.view, drainDir: t.drainDir()})
	}
	if len(targets) == 0 {
		return errors.New("没有一个面板的会话建得起来")
	}
	<-ctx.Done()
	loopCancel()
	shutdownTenants(log, engine, targets)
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

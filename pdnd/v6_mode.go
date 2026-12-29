package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/node"
	"github.com/aegispanel/nodeagent/panel"
	"github.com/aegispanel/nodeagent/v6core"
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

func v6SessionFeatures() []string {
	return []string{
		panel.FeatureUsersDelta,
		panel.FeatureCertACME,
		panel.FeatureHy2Hop,
		panel.FeatureProtoHY3,
		panel.FeatureProtoFless,
		panel.FeatureProtoFraw,
		panel.FeatureListenIP,
		panel.FeatureDefense,
	}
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
		Features:     v6SessionFeatures(),
		Applied:      t.srv.Applied,
		RuleSets:     t.srv.RuleSetsHave,
		Logger:       t.log,
	})
	if err != nil {
		return nil, err
	}
	t.srv.Start()
	return sess, nil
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
		return fmt.Errorf("\u542f\u52a8 V6 \u5185\u6838\u5931\u8d25: %w", err)
	}
	defer engine.Close()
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
	sessCtx, sessCancel := context.WithCancel(context.Background())
	loopCtx, loopCancel := context.WithCancel(ctx)
	defer sessCancel()
	defer loopCancel()
	var targets []shutdownTarget
	for _, t := range tenants {
		sess, sessErr := initV6Tenant(t, engine, binSHA, panel.NewSession)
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
		return errors.New("\u6ca1\u6709\u4e00\u4e2a\u9762\u677f\u7684\u4f1a\u8bdd\u5efa\u5f97\u8d77\u6765")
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

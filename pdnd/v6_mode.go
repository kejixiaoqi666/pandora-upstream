package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

func v6SessionFeatures() []string {
	return []string{
		panel.FeatureUsersDelta,
		panel.FeatureCertACME,
		panel.FeatureHy2Hop,
		panel.FeatureProtoHY3,
		panel.FeatureProtoFless,
		panel.FeatureProtoFraw,
		panel.FeatureListenIP,
	}
}

func v6SelfCheck(bin string) error {
	if strings.TrimSpace(bin) == "" {
		return fmt.Errorf("-v6-bin is empty")
	}
	ctx := context.Background()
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
		var nodeCerts node.CertManager
		if t.certs != nil {
			nodeCerts = t.certs
		}
		t.srv = node.New(node.Options{ServerID: t.identity.ServerID(), Kernel: kernelFor(engine, t.view), Logger: t.log, CacheDir: t.spec.StateDir, Certs: nodeCerts})
		t.srv.Start()
		sess, sessErr := panel.NewSession(panel.SessionOptions{Address: t.spec.Address, Channels: t.spec.Channels, PolicyFile: t.spec.policyFile(), Identity: t.identity, AgentVersion: buildVersion, BinarySHA256: binSHA, Features: v6SessionFeatures(), Applied: t.srv.Applied, RuleSets: t.srv.RuleSetsHave, Logger: t.log})
		if sessErr != nil {
			return sessErr
		}
		t.loopDone = make(chan struct{})
		go func(t *tenant, s *panel.Session) { defer close(t.loopDone); t.srv.Run(loopCtx, s) }(t, sess)
		t.sessDone = make(chan struct{})
		go func(s *panel.Session, done chan struct{}) { defer close(done); _ = s.Run(sessCtx) }(sess, t.sessDone)
		targets = append(targets, shutdownTarget{name: t.spec.Name, srv: t.srv, loopDone: t.loopDone, view: t.view})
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

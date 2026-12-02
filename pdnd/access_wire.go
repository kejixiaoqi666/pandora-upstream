package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"

	"github.com/aegispanel/nodeagent/access"
	nativekernel "github.com/aegispanel/nodeagent/kernel"
)

// startAccess 按本机 access.json 起访问留证；文件不存在、没开或出错都保持关闭（只记日志），转发不受影响。
// 返回的函数通知聚合协程收尾并等它把最后一个窗口写完（要在内核关闭之前调用）。
func startAccess(ctx context.Context, kernel *nativekernel.NativeCore, cfg *config, log *slog.Logger) func() {
	noop := func() {}
	if accessConfigPath == "" {
		return noop
	}
	ac, err := access.LoadConfig(accessConfigPath)
	if err != nil {
		log.Warn("访问留证配置无效，保持关闭", "err", err)
		return noop
	}
	if !ac.Enabled {
		return noop
	}
	dir := ac.Dir
	if dir == "" {
		dir = filepath.Join(cfg.stateDir(), "access")
	}
	rec, err := access.New(ac, dir, log)
	if err != nil {
		log.Warn("访问留证起不来，保持关闭", "err", err)
		return noop
	}
	kernel.SetAccessRecorder(rec)
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rec.Run(ctx)
	}()
	log.Info("访问留证已开启", "dir", dir, "window_seconds", ac.WindowSeconds, "retention_days", ac.RetentionDays)
	return func() { cancel(); wg.Wait() }
}

// accessFeatureOn 告诉 Hello 要不要声明 access_v1：只有本机 access.json 开着才声明，没开的节点面板不会发 ack 也不会等它的上报。
func accessFeatureOn() bool {
	if accessConfigPath == "" {
		return false
	}
	ac, err := access.LoadConfig(accessConfigPath)
	return err == nil && ac.Enabled
}

package main

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 上一次的结局按标记与 panic 输出判：panic、被杀、带错误退出各记一次；主机在进程跑着时重启过的不算；正常退出不记。
func TestProcessHealthOutcomes(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	boot := now.Add(-48 * time.Hour)

	// 第一次启动：什么都没有
	p := openProcessHealth(dir, clock, boot, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 0 || h.GetStartedUnix() != now.Unix() {
		t.Fatalf("首次启动: %v", h)
	}
	// 没调 Exit 就没了 = 被杀
	now = now.Add(time.Hour)
	p = openProcessHealth(dir, clock, boot, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 1 || h.GetLastExitReason() != exitKilled {
		t.Fatalf("被杀: %v", h)
	}
	// panic：运行时把栈写进 crash.txt
	crash := "panic: runtime error: index out of range [3] with length 3\n\ngoroutine 7 [running]:\n" +
		"panic({0x1, 0x2})\n\t/usr/local/go/src/runtime/panic.go:1\n" +
		"github.com/aegispanel/nodeagent/kernel.(*NativeCore).apply(0xc0)\n\t/src/kernel/apply.go:42 +0x1\n"
	if err := os.WriteFile(filepath.Join(dir, "crash.txt"), []byte(crash), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	p = openProcessHealth(dir, clock, boot, log)
	h := p.Hello()
	if h.GetUncleanExits_24H() != 2 || h.GetLastExitReason() != exitPanic ||
		h.GetLastExitDetail() != "panic: runtime error: index out of range [N] with length N @ github.com/aegispanel/nodeagent/kernel.(*NativeCore).apply" {
		t.Fatalf("panic: %v", h)
	}
	// 带错误退出：下次启动时报
	p.Exit(errors.New("启动内核失败: listen tcp :443: bind: permission denied"))
	now = now.Add(time.Minute)
	p = openProcessHealth(dir, clock, boot, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 3 || h.GetLastExitReason() != exitWithError || h.GetLastExitDetail() != "启动内核失败" {
		t.Fatalf("带错误退出: %v", h)
	}
	// 正常退出不记
	p.Exit(nil)
	now = now.Add(time.Minute)
	p = openProcessHealth(dir, clock, boot, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 3 {
		t.Fatalf("正常退出不该记: %v", h)
	}
	// 进程跑着的时候主机重启了：不是程序的事
	now = now.Add(time.Hour)
	p = openProcessHealth(dir, clock, now.Add(-time.Minute), log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 3 {
		t.Fatalf("主机重启不该算: %v", h)
	}
	// 24 小时后过期
	p.Exit(nil)
	now = now.Add(25 * time.Hour)
	p = openProcessHealth(dir, clock, boot, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 0 || h.GetLastExitReason() != "" {
		t.Fatalf("24 小时外的不该报: %v", h)
	}
}

func TestClipDetail(t *testing.T) {
	s := clipDetail(strings.Repeat("错", 200) + "\n")
	if len(s) > maxExitDetail || strings.ContainsRune(s, '\n') || !strings.HasPrefix(s, "错") {
		t.Fatalf("clip: %d %q", len(s), s[:9])
	}
}

// 程序自己 panic 出来的消息与错误文本可能带配置、凭据：不报，只报类别与函数名
func TestCrashSummaryDropsMessages(t *testing.T) {
	got := summarizeCrash([]byte("panic: 连不上 vless://uuid-secret@host:443\n\ngoroutine 1 [running]:\nmain.run(0x1)\n"))
	if got != "panic @ main.run" {
		t.Fatalf("summary: %q", got)
	}
	if c := errorClass("读取身份失败: open /var/lib/pandora-native/identity/key.pem: permission denied"); c != "读取身份失败" {
		t.Fatalf("class: %q", c)
	}
}

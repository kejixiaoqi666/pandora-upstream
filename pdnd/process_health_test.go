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
	p := openProcessHealth(dir, clock, boot, false, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 0 || h.GetStartedUnix() != now.Unix() {
		t.Fatalf("首次启动: %v", h)
	}
	// 没调 Exit 就没了 = 被杀
	now = now.Add(time.Hour)
	p = openProcessHealth(dir, clock, boot, false, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 1 || h.GetLastExitReason() != exitKilled {
		t.Fatalf("被杀: %v", h)
	}
	// panic：运行时把栈写进 crash.txt
	crash := "panic: runtime error: index out of range [3] with length 3\n\ngoroutine 7 [running]:\n" +
		"panic({0x1, 0x2})\n\t/usr/local/go/src/runtime/panic.go:1\n" +
		"github.com/aegispanel/nodeagent/kernel.(*NativeCore).apply(0xc0)\n\t/src/kernel/apply.go:42 +0x1\n"
	crashPath := filepath.Join(dir, "crash.txt")
	if err := os.WriteFile(crashPath, []byte(crash), 0o600); err != nil {
		t.Fatal(err)
	}
	// panic 的时间取 crash.txt 的 mtime：钉到假时钟上，否则真实时间一过就落进 24 小时窗口
	if err := os.Chtimes(crashPath, now, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	p = openProcessHealth(dir, clock, boot, false, log)
	h := p.Hello()
	if h.GetUncleanExits_24H() != 2 || h.GetLastExitReason() != exitPanic ||
		h.GetLastExitDetail() != "panic: runtime error: index out of range [N] with length N @ github.com/aegispanel/nodeagent/kernel.(*NativeCore).apply" {
		t.Fatalf("panic: %v", h)
	}
	// 带错误退出：下次启动时报
	p.Exit(errors.New("启动内核失败: listen tcp :443: bind: permission denied"))
	now = now.Add(time.Minute)
	p = openProcessHealth(dir, clock, boot, false, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 3 || h.GetLastExitReason() != exitWithError || h.GetLastExitDetail() != "启动内核失败" {
		t.Fatalf("带错误退出: %v", h)
	}
	// 正常退出不记
	p.Exit(nil)
	now = now.Add(time.Minute)
	p = openProcessHealth(dir, clock, boot, false, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 3 {
		t.Fatalf("正常退出不该记: %v", h)
	}
	// 进程跑着的时候主机重启了：不是程序的事
	now = now.Add(time.Hour)
	p = openProcessHealth(dir, clock, now.Add(-time.Minute), false, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 3 {
		t.Fatalf("主机重启不该算: %v", h)
	}
	// 24 小时后过期
	p.Exit(nil)
	now = now.Add(25 * time.Hour)
	p = openProcessHealth(dir, clock, boot, false, log)
	if h := p.Hello(); h.GetUncleanExits_24H() != 0 || h.GetLastExitReason() != "" {
		t.Fatalf("24 小时外的不该报: %v", h)
	}
}

// 热升级交接（12-14 生产：从 v…4155 热升级的 32 台全报了 killed）：新进程起来时旧进程还在跑、交接完不清标记，
// 这不算非正常退出，也不把旧进程报过的那次再报一遍；交接出来的进程之后真被杀照样报。
func TestProcessHealthHandoff(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	now := time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	boot := now.Add(-48 * time.Hour)

	openProcessHealth(dir, clock, boot, false, log)
	now = now.Add(time.Minute)
	openProcessHealth(dir, clock, boot, false, log) // 被杀一次，这个进程的 Hello 已报过
	now = now.Add(30 * time.Minute)
	h := openProcessHealth(dir, clock, boot, true, log).Hello() // 旧进程还活着，交接出新进程
	if h.GetUncleanExits_24H() != 1 || h.GetLastExitReason() != "" || h.GetLastExitUnix() != 0 || h.GetStartedUnix() != now.Unix() {
		t.Fatalf("热交接: %v", h)
	}
	now = now.Add(time.Hour) // 旧进程 errRetired 退出不碰标记；新进程没调 Exit 就没了
	if h := openProcessHealth(dir, clock, boot, false, log).Hello(); h.GetUncleanExits_24H() != 2 || h.GetLastExitReason() != exitKilled {
		t.Fatalf("交接后被杀: %v", h)
	}
}

// 交接失败、旧进程接着服务：交接出来的进程带错误退出清掉了标记，旧进程 Rearm 后真被杀照样报；交接出来的进程 panic
// 了的，下一次交接照样报 panic。
func TestProcessHealthFailedHandoff(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	now := time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	boot := now.Add(-48 * time.Hour)

	parent := openProcessHealth(dir, clock, boot, false, log)
	now = now.Add(time.Minute)
	openProcessHealth(dir, clock, boot, true, log).Exit(errors.New("新进程连接面板超时"))
	parent.Rearm()
	now = now.Add(time.Hour) // 旧进程之后被杀
	next := openProcessHealth(dir, clock, boot, false, log)
	if h := next.Hello(); h.GetUncleanExits_24H() != 2 || h.GetLastExitReason() != exitKilled {
		t.Fatalf("交接失败后旧进程被杀: %v", h)
	}
	next.Exit(nil)

	parent = openProcessHealth(dir, clock, boot, false, log)
	openProcessHealth(dir, clock, boot, true, log) // 交接出来的进程 panic 了
	crash := "panic: boom\n\ngoroutine 1 [running]:\nmain.run(0x1)\n"
	if err := os.WriteFile(filepath.Join(dir, "crash.txt"), []byte(crash), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "crash.txt"), now, now); err != nil {
		t.Fatal(err)
	}
	parent.Rearm()
	now = now.Add(time.Minute)
	if h := openProcessHealth(dir, clock, boot, true, log).Hello(); h.GetUncleanExits_24H() != 3 || h.GetLastExitReason() != exitPanic {
		t.Fatalf("交接出来的进程 panic: %v", h)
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

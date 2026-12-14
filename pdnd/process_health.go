package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// 进程健康（xiaobai 12-12 定补代码监控）：机器在线而 pdnd 反复崩溃、被杀、起不来时，面板只看到会话断了又连，
// 和网络抖动分不出来。所以进程自己记：启动时在状态目录留「运行中」标记，正常退出时清掉；下次启动标记还在就是上一次
// 非正常退出。panic 的栈经 debug.SetCrashOutput 写进 crash.txt；主机在那之后重启过的不算（机器的事，不归程序）。
// 结论随 Hello 的 process 字段报给面板，面板记日志，报错分组按原因归类、开修复线程。

const (
	exitPanic     = "panic"
	exitKilled    = "killed"
	exitWithError = "exit_error"
	exitWindow    = 24 * time.Hour
	maxExitDetail = 300
	// maxCrashRead 是启动时读 crash.txt 的上限：几万个 goroutine 的崩溃输出能有几百 MB，整份读会在启动时再 OOM。
	// panic 行与崩溃的 goroutine 在最前面，前缀够用
	maxCrashRead   = 256 << 10
	processDirName = "process"
)

// processState 是落盘的 state.json。Started 非零 = 有一个进程在跑（或没来得及清就没了）。
type processState struct {
	Started    int64   `json:"started"`
	Exits      []int64 `json:"exits"`
	LastAt     int64   `json:"last_at"`
	LastReason string  `json:"last_reason"`
	LastDetail string  `json:"last_detail"`
}

type processHealth struct {
	dir   string
	now   func() time.Time
	log   *slog.Logger
	mu    sync.Mutex
	st    processState
	crash *os.File
	// started 是本进程的启动时间，Rearm 用；状态目录不可用时为 0
	started int64
}

// openProcessHealth 读上一次的结局、记下这一次启动、接上 panic 输出。状态目录写不进去只记日志：不拦进程启动。
// boot 是本机这次开机的时间（零值 = 读不到，不按主机重启判）。handoff 表示本进程是热升级交接出来的：上一个进程这时
// 还在跑，交接完以 errRetired 退出、不清标记，所以它的标记不是非正常退出。
func openProcessHealth(dir string, now func() time.Time, boot time.Time, handoff bool, log *slog.Logger) *processHealth {
	p := &processHealth{dir: dir, now: now, log: log}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Warn("进程健康记录不可用", "dir", dir, "err", err)
		return p
	}
	if b, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil {
		_ = json.Unmarshal(b, &p.st)
	}
	t := now()
	if p.st.Started != 0 {
		crashPath := filepath.Join(dir, "crash.txt")
		reason, detail, at := exitKilled, "", t
		if handoff {
			// 上一个进程正把监听交给本进程，不是被杀。它之前的非正常退出已由它自己的 Hello 报过，本进程不再报（24 小时的
			// 次数照留），否则每次热升级都把同一次退出再报一遍。crash.txt 有内容是上一次交接失败、交接出来的进程 panic 了，照报
			reason = ""
			p.st.LastAt, p.st.LastReason, p.st.LastDetail = 0, "", ""
		}
		if b, err := readHead(crashPath, maxCrashRead); err == nil && len(b) > 0 {
			reason, detail = exitPanic, summarizeCrash(b)
			if fi, err := os.Stat(crashPath); err == nil {
				at = fi.ModTime()
			}
		}
		if reason == exitKilled && !boot.IsZero() && boot.Unix() > p.st.Started {
			reason = "" // 进程跑着的时候主机重启了
		}
		if reason != "" {
			p.record(reason, detail, at)
			log.Warn("上一次进程非正常退出", "reason", reason, "detail", detail)
		}
	}
	p.st.Started = t.Unix()
	p.started = p.st.Started
	p.save()
	f, err := os.OpenFile(filepath.Join(dir, "crash.txt"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		log.Warn("panic 输出接不上", "err", err)
		return p
	}
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		log.Warn("panic 输出接不上", "err", err)
	}
	p.crash = f
	return p
}

// record 记一次非正常退出，只留 24 小时内的。调用方持锁或还在单线程的打开阶段。
func (p *processHealth) record(reason, detail string, at time.Time) {
	p.st.LastAt, p.st.LastReason, p.st.LastDetail = at.Unix(), reason, clipDetail(detail)
	p.st.Exits = append(p.st.Exits, at.Unix())
	cut := p.now().Add(-exitWindow).Unix()
	keep := p.st.Exits[:0]
	for _, e := range p.st.Exits {
		if e >= cut {
			keep = append(keep, e)
		}
	}
	p.st.Exits = keep
}

// save 原子地写 state.json。
func (p *processHealth) save() {
	b, _ := json.Marshal(p.st)
	tmp := filepath.Join(p.dir, "state.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		p.log.Warn("进程健康记录写不进去", "err", err)
		return
	}
	if err := os.Rename(tmp, filepath.Join(p.dir, "state.json")); err != nil {
		p.log.Warn("进程健康记录写不进去", "err", err)
	}
}

// Exit 在进程退出前调：err 为空是正常退出，只清标记；否则记一次带错误退出（下次启动时报）。
func (p *processHealth) Exit(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.st.Started == 0 {
		return
	}
	if err != nil {
		p.record(exitWithError, errorClass(err.Error()), p.now())
	}
	p.st.Started = 0
	p.save()
	if p.crash != nil {
		_ = p.crash.Close()
	}
}

// Rearm 在热交接失败、本进程接着服务时调（交接出来的进程已被收掉）：那个进程启动时改写了标记，带错误退出时还清掉了，
// 重新记上本进程在跑，否则本进程之后真被杀会漏报；它记下的非正常退出照留。
func (p *processHealth) Rearm() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started == 0 {
		return
	}
	if b, err := os.ReadFile(filepath.Join(p.dir, "state.json")); err == nil {
		var st processState
		if json.Unmarshal(b, &st) == nil {
			p.st = st
		}
	}
	p.st.Started = p.started
	p.save()
}

// Hello 是这次要随 Hello 报的进程健康；会话在自己的 goroutine 里调，持锁读。
func (p *processHealth) Hello() *nodev1.ProcessHealth {
	p.mu.Lock()
	defer p.mu.Unlock()
	cut := p.now().Add(-exitWindow).Unix()
	out := &nodev1.ProcessHealth{StartedUnix: p.st.Started}
	for _, e := range p.st.Exits {
		if e >= cut {
			out.UncleanExits_24H++
		}
	}
	if p.st.LastAt >= cut {
		out.LastExitUnix, out.LastExitReason, out.LastExitDetail = p.st.LastAt, p.st.LastReason, p.st.LastDetail
	}
	return out
}

// 上报的说明只有固定的类别与函数名（多面板时发给每个面板、进面板日志）：panic 消息与错误文本可能带配置、凭据，原文只在
// 节点本地的 crash.txt 与日志里。
var (
	crashFuncRe = regexp.MustCompile(`^[A-Za-z0-9_./()*\[\]-]{1,200}$`)
	digitsRe    = regexp.MustCompile(`[0-9]+`)
)

// summarizeCrash 从 Go 运行时的崩溃输出里取类别与崩溃的 goroutine 里第一个不是运行时、不是 panic 本身的函数：
// 「panic: runtime error: index out of range [N] with length N @ github.com/…/kernel.(*x).y」。运行时自己报的
// runtime error 留消息（数字换成 N），程序 panic 出来的消息不留，只写「panic」。
func summarizeCrash(b []byte) string {
	var head, fn string
	inStack := false
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case head == "" && strings.HasPrefix(l, "panic: runtime error: "):
			head = digitsRe.ReplaceAllString(strings.TrimSuffix(l, " [recovered]"), "N")
		case head == "" && strings.HasPrefix(l, "panic: "):
			head = "panic"
		case head == "" && strings.HasPrefix(l, "fatal error: "):
			head = "fatal error"
		case head != "" && !inStack && strings.HasPrefix(l, "goroutine ") && strings.Contains(l, "[running]"):
			inStack = true
		case inStack && fn == "" && l != "" && !strings.HasPrefix(l, "\t"):
			name := l
			if i := strings.LastIndex(name, "("); i > 0 {
				name = name[:i]
			}
			if !strings.HasPrefix(name, "panic") && !strings.HasPrefix(name, "runtime.") && crashFuncRe.MatchString(name) {
				fn = name
			}
		}
	}
	if head == "" {
		head = "崩溃输出里没有 panic 行"
	}
	if fn != "" {
		head += " @ " + fn
	}
	return head
}

// errorClass 只留错误的第一段（run 自己写的「启动内核失败」一类前缀），后面带地址、路径的部分不报。
func errorClass(s string) string {
	if i := strings.IndexAny(s, ":："); i >= 0 {
		s = s[:i]
	}
	return digitsRe.ReplaceAllString(strings.TrimSpace(s), "N")
}

// readHead 读文件的前 n 字节。
func readHead(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

// clipDetail 去掉控制字符并截到 maxExitDetail 字节（不切断 UTF-8）。
func clipDetail(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > maxExitDetail {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// hostBootTime 读 /proc/stat 的 btime；读不到返回零值。
func hostBootTime() time.Time {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	for l := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "btime "); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return time.Unix(n, 0)
			}
		}
	}
	return time.Time{}
}

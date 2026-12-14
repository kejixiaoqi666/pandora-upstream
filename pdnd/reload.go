//go:build linux

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel"
	"github.com/aegispanel/nodeagent/node"
	"github.com/aegispanel/nodeagent/upgrade"
	"golang.org/x/sys/unix"
)

const reloadPath = upgrade.DefaultStateParent + "/reload.sock"
const inheritKey = "PANDORA_LISTENERS"

var errRetired = errors.New("已交接")
var errPredecessor = errors.New("上一代仍有连接")

// requestReload 是 ExecReload，跑的是助手刚换上的新二进制，systemd 给它 MAINPID。
// 客户端的 QUIC 长连接一直保活时上一代永远排不空，运行中的进程（含已发布的旧版）
// 会一直以 errPredecessor 拒绝交接。这时结束上一代、等它退出后再请求。
// 时间预算：退出等 20 秒、暂态重试 15 秒、最后一次交接 40 秒，合计在 systemd
// 缺省的 90 秒 reload 时限之内。
func requestReload(path string, mainPID int) error {
	err := askReload(path)
	if err == nil || mainPID <= 1 || !strings.Contains(err.Error(), errPredecessor.Error()) {
		return err
	}
	if err := retirePredecessor(mainPID, 20*time.Second); err != nil {
		return fmt.Errorf("%s；结束上一代失败：%w", errPredecessor, err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		err = askReload(path)
		if err == nil || !afterRetire(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// afterRetire 判断上一代刚退出时的暂态，这几种都发生在起下一代之前，重试安全：
// 主进程拒绝交接后要重建面板会话才重新监听 reload.sock（连不上）；控制通道 EOF
// 先于各 UDP 监听读完转发队列（handoff.Export 报尚未排空）或先于 AttachDrain(nil)。
// 连上之后的读超时不重试：交接可能已经提交。
func afterRetire(err error) bool {
	if errors.Is(err, unix.ECONNREFUSED) || errors.Is(err, unix.ENOENT) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, errPredecessor.Error()) || strings.Contains(msg, "上一代尚未排空")
}

// retirePredecessor 给主进程的父进程发 SIGTERM 并等它退出。交接出来的新代是上一代
// 的子进程，所以只认同一服务 cgroup、同一进程名的父进程；上一代收到 SIGTERM 后照常
// 关停内核、落盘尾流量再退出。父进程已不是上一代（被收养）时什么都不做。
func retirePredecessor(mainPID int, wait time.Duration) error {
	ppid, err := parentPID(mainPID)
	if err != nil || ppid <= 1 {
		return err
	}
	for _, f := range []string{"cgroup", "comm"} {
		a, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", mainPID, f))
		if err != nil {
			return err
		}
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", ppid, f))
		if err != nil {
			return err
		}
		if string(a) != string(b) {
			return fmt.Errorf("主进程的父进程 %d 不是上一代节点端", ppid)
		}
	}
	fd, err := unix.PidfdOpen(ppid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// 拿到 pidfd 后再核一次父子关系：PID 若已被复用，主进程早被收养，父进程号对不上。
	if again, err := parentPID(mainPID); err != nil || again != ppid {
		return err
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil {
		if errors.Is(err, unix.ESRCH) {
			return nil
		}
		return err
	}
	deadline := time.Now().Add(wait)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return fmt.Errorf("上一代 %d 在 %s 内没有退出", ppid, wait)
		}
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(left.Milliseconds())+1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
	}
}

func parentPID(pid int) (int, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	// 进程名里可能有空格和括号，从最后一个 ')' 之后数：状态、父进程号。
	s := string(raw)
	i := strings.LastIndexByte(s, ')')
	fields := strings.Fields(s[i+1:])
	if i < 0 || len(fields) < 2 {
		return 0, fmt.Errorf("读不懂 /proc/%d/stat", pid)
	}
	return strconv.Atoi(fields[1])
}

func askReload(path string) error {
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(40 * time.Second)); err != nil {
		return err
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return err
	}
	if line != "ok\n" {
		return errors.New(line)
	}
	return nil
}

func waitReload(ctx context.Context, env upgradeEnv, log *slog.Logger) net.Conn {
	if env.exe == upgrade.DefaultBinPath {
		if err := upgrade.PrepareLegacyNotify(); err != nil {
			log.Warn("旧单元无法启用热升级", "err", err)
		}
	}
	if env.exe != upgrade.DefaultBinPath || os.Getenv("NOTIFY_SOCKET") == "" {
		<-ctx.Done()
		return nil
	}
	_ = os.Remove(reloadPath)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: reloadPath, Net: "unix"})
	if err != nil {
		log.Error("热升级入口不可用", "err", err)
		<-ctx.Done()
		return nil
	}
	defer l.Close()
	l.SetUnlinkOnClose(false)
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	c, err := l.Accept()
	if err != nil {
		<-ctx.Done()
		return nil
	}
	return c
}

// 交接前只交换快照摘要。旧进程收到新进程已连上面板的确认，才停止接客。
type channel struct {
	net.Conn
	detach func()
	in     *json.Decoder
	out    *json.Encoder
}

func control(f *os.File) (*channel, error) {
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	if err := c.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		c.Close()
		return nil, err
	}
	return &channel{Conn: c, in: json.NewDecoder(c), out: json.NewEncoder(c)}, nil
}
func (c *channel) expect(want string) error {
	var got string
	if err := c.in.Decode(&got); err != nil {
		return err
	}
	if got != want {
		return errors.New("交接状态或配置名单不匹配")
	}
	return nil
}
func fingerprint(ts []*tenant) (string, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, t := range ts {
		cfg, users := t.srv.Applied()
		ids := t.srv.HandoffUsers()
		slices.Sort(ids)
		d, s := t.srv.HandoffLimits("")
		for _, v := range []any{t.identity.ServerID(), cfg, users, ids, d, s} {
			if err := enc.Encode(v); err != nil {
				return "", err
			}
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
func inheritListeners() (*channel, error) {
	manifest, ok := os.LookupEnv(inheritKey)
	if !ok {
		return nil, nil
	}
	os.Unsetenv(inheritKey)
	if err := handoff.Import(manifest); err != nil {
		return nil, err
	}
	return control(os.NewFile(3, "parent"))
}
func (c *channel) ready(ts []*tenant, k *kernel.NativeCore) error {
	fd, err := strconv.Atoi(os.Getenv("PANDORA_QUOTA_FD"))
	if err != nil || fd < 4 {
		return errors.New("缺少连接名额表")
	}
	os.Unsetenv("PANDORA_QUOTA_FD")
	f := os.NewFile(uintptr(fd), "quota")
	defer f.Close()
	devices := os.NewFile(uintptr(fd+1), "devices")
	defer devices.Close()
	c.detach, err = mapQuotas(k, ts, f, devices, false)
	if err != nil {
		return err
	}
	if err := handoff.Ready(); err != nil {
		return err
	}
	sum, err := fingerprint(ts)
	if err != nil {
		return err
	}
	if err := c.out.Encode(sum); err != nil {
		return err
	}
	return c.expect("connect")
}

// 只在持久报告目录交接流量。控制通道断开时，新代仍能按原报告 ID 补报。
func persistTraffic(ts []*tenant, traffic map[string][]core.UserTraffic) {
	for _, t := range ts {
		rows := traffic
		if t.view != nil {
			rows = t.view.Filter(traffic)
		}
		for {
			err := node.PersistDrain(t.drainDir(), rows)
			if err == nil {
				break
			}
			t.log.Error("尾流量未落盘，保留原批次重试", "err", err)
			time.Sleep(time.Second)
		}
	}
}

type drainFrame struct {
	Online map[string]map[int64][]string
	Done   bool
}
type change struct {
	Tag    string
	Remove []string
	Stop   bool
}

func (c *channel) activate(ctx context.Context, k *kernel.NativeCore) error {
	if err := c.out.Encode("welcome"); err != nil {
		return err
	}
	if err := c.expect("commit"); err != nil {
		return err
	}
	if err := handoff.Activate(); err != nil {
		return err
	}
	if err := c.out.Encode("active"); err != nil {
		return err
	}
	if err := c.expect("promoted"); err != nil {
		return err
	}
	if err := c.SetDeadline(time.Time{}); err != nil {
		return err
	}
	k.AttachDrain(func(tag string, ids []string, stop bool) {
		if err := c.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			c.Close()
			return
		}
		if err := c.out.Encode(change{tag, ids, stop}); err != nil {
			c.Close()
		}
	})
	go func() {
		defer c.Close()
		defer k.AttachDrain(nil)
		defer c.detach()
		for ctx.Err() == nil {
			var frame drainFrame
			if err := c.in.Decode(&frame); err != nil {
				return
			}
			k.SetDrainOnline(frame.Online)
			if frame.Done {
				return
			}
		}
	}()
	return nil
}
func replaceProcess(ctx context.Context, ts []*tenant, k *kernel.NativeCore, disconnect func(), request net.Conn) error {
	if k.Draining() {
		return errPredecessor
	}
	if !ts[0].spec.Primary {
		return errors.New("主面板身份不可用")
	}
	for _, t := range ts {
		if err := t.srv.PrepareHandoff(); err != nil {
			return fmt.Errorf("面板 %s: %w", t.spec.Name, err)
		}
	}
	tr, err := handoff.Export()
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			tr.Abort()
		}
	}()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	child := os.NewFile(uintptr(pair[1]), "child")
	defer child.Close()
	c, err := control(os.NewFile(uintptr(pair[0]), "parent"))
	if err != nil {
		return err
	}
	defer c.Close()
	cmd := exec.Command(upgrade.DefaultBinPath, os.Args[1:]...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), inheritKey+"="+tr.Manifest)
	cmd.ExtraFiles = append([]*os.File{child}, tr.Files...)
	fd, err := unix.MemfdCreate("pdnd-quota", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), "quota")
	defer f.Close()
	devFD, err := unix.MemfdCreate("pdnd-devices", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return err
	}
	devices := os.NewFile(uintptr(devFD), "devices")
	defer devices.Close()
	detach, err := mapQuotas(k, ts, f, devices, true)
	if err != nil {
		return err
	}
	defer detach()
	cmd.Env = append(cmd.Env, fmt.Sprintf("PANDORA_QUOTA_FD=%d", 3+len(cmd.ExtraFiles)))
	cmd.ExtraFiles = append(cmd.ExtraFiles, f, devices)
	if err := cmd.Start(); err != nil {
		return err
	}
	child.Close()
	defer func() {
		if !committed {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	sum, err := fingerprint(ts)
	if err != nil {
		return err
	}
	if err := c.expect(sum); err != nil {
		return err
	}
	disconnect()
	if err := c.out.Encode("connect"); err != nil {
		return err
	}
	if err := c.expect("welcome"); err != nil {
		return err
	}
	notify, err := net.Dial("unixgram", os.Getenv("NOTIFY_SOCKET"))
	if err != nil {
		return err
	}
	defer notify.Close()
	if err := c.out.Encode("commit"); err != nil {
		return err
	}
	if err := c.expect("active"); err != nil {
		return err
	}
	if err := tr.Commit(func() error {
		_, err := fmt.Fprintf(notify, "MAINPID=%d\n", cmd.Process.Pid)
		return err
	}); err != nil {
		return err
	}
	committed = true
	defer func() {
		if err := tr.Finish(); err != nil {
			slog.Error("结束交接失败", "err", err)
		}
	}()
	defer func() {
		traffic, err := k.CloseAndDrainTraffic()
		if err != nil {
			slog.Error("旧代关闭异常", "err", err)
		}
		persistTraffic(ts, traffic)
	}()
	if err := c.out.Encode("promoted"); err != nil {
		fmt.Fprintln(request, err)
		request.Close()
		return errRetired
	}
	_ = c.SetDeadline(time.Time{})
	fmt.Fprintln(request, "ok")
	request.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			var op change
			if err := c.in.Decode(&op); err != nil {
				return
			}
			if op.Stop {
				_ = k.DelInbound(op.Tag)
			} else {
				_ = k.DelUsers(op.Tag, op.Remove)
			}
		}
	}()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	idle := 0
	for {
		select {
		case <-ctx.Done():
			return errRetired
		case <-done:
			return errRetired
		case <-ticker.C:
			if k.UpgradeBusy() {
				idle = 0
			} else {
				idle++
			}
			frame := drainFrame{Done: idle >= 4}
			if !frame.Done {
				traffic, online := k.DrainSnapshot()
				persistTraffic(ts, traffic)
				frame.Online = online
			} else {
				traffic, err := k.CloseAndDrainTraffic()
				if err != nil {
					slog.Error("旧代关闭异常", "err", err)
				}
				persistTraffic(ts, traffic)
			}
			if err := c.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return errRetired
			}
			if err := c.out.Encode(frame); err != nil || frame.Done {
				return errRetired
			}
		}
	}
}

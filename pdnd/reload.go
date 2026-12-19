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

// 交接各层的期限，怎么套见 main.go 的 handoverWelcomeWithin。
const (
	handoverControlTimeout = 30 * time.Second
	reloadWait             = 40 * time.Second
)

// handoverErrorPath 记热交接为什么没成；升级助手 reload 失败时读进回报的详情（upgrade.FileHandoverError）。
const handoverErrorPath = upgrade.DefaultStateDir + "/" + upgrade.FileHandoverError

var errRetired = errors.New("已交接")

func requestReload() error {
	c, err := net.DialTimeout("unix", reloadPath, time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(reloadWait)); err != nil {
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

// recordHandoverFailure 记下交接为什么没成，写不了不影响交接本身。新进程知道卡在哪一步，覆盖着写；
// 旧进程只在没人写过时补上自己看到的原因（新进程先写好再退出，旧进程随后才读到控制通道断开，
// 先后反过来时新进程覆盖掉）。助手 reload 之前删掉旧的，所以这里不必清。
func recordHandoverFailure(err error, child bool) {
	flag := os.O_WRONLY | os.O_CREATE | unix.O_NOFOLLOW
	if child {
		flag |= os.O_TRUNC
	} else {
		flag |= os.O_EXCL
	}
	f, ferr := os.OpenFile(handoverErrorPath, flag, 0o600)
	if ferr != nil {
		return
	}
	defer f.Close()
	msg := err.Error()
	if len(msg) > upgrade.MaxHandoverErrorBytes {
		msg = strings.ToValidUTF8(msg[:upgrade.MaxHandoverErrorBytes], "")
	}
	_, _ = f.WriteString(msg)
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
	if err := c.SetDeadline(time.Now().Add(handoverControlTimeout)); err != nil {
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
	// 老版本只有 Done，不能据此认定旧代正常退出。
	Outcome string `json:",omitempty"`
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
			slog.Warn("旧代变更通道异常", "reason", "deadline")
			c.Close()
			return
		}
		if err := c.out.Encode(change{tag, ids, stop}); err != nil {
			slog.Warn("旧代变更通道异常", "reason", "write")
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
				slog.Warn("旧代排空结果缺失", "reason", "read")
				return
			}
			k.SetDrainOnline(frame.Online)
			if frame.Done {
				switch frame.Outcome {
				case "drained":
					slog.Info("旧代排空验收通过")
				case "":
					slog.Info("旧版未提供排空结果")
				default:
					slog.Warn("旧代排空验收异常", "reason", frame.Outcome)
				}
				return
			}
		}
	}()
	return nil
}
func replaceProcess(ctx context.Context, ts []*tenant, k *kernel.NativeCore, disconnect func(), request net.Conn) error {
	if k.Draining() {
		return errors.New("上一代仍有连接")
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
	start := time.Now()
	reason := c.drainOld(ctx, ts, k, request)
	traffic, left, closeErr := k.CloseWithDrainCount()
	persistTraffic(ts, traffic)
	finishErr := tr.Finish()
	outcome := reason
	if reason == "idle" {
		switch {
		case closeErr != nil || finishErr != nil:
			outcome = "close_failed"
		case left > 0:
			outcome = "forced"
		default:
			outcome = "drained"
		}
		if !c.sendDrain(drainFrame{Done: true, Outcome: outcome}) {
			slog.Warn("旧代排空结果发送失败")
		}
	}
	level := slog.LevelWarn
	if outcome == "drained" {
		level = slog.LevelInfo
	}
	slog.Log(ctx, level, "旧代交接结束", "reason", reason, "outcome", outcome, "remaining", left,
		"close_failed", closeErr != nil, "finish_failed", finishErr != nil, "elapsed", time.Since(start))
	return errRetired
}

func (c *channel) sendDrain(frame drainFrame) bool {
	return c.SetWriteDeadline(time.Now().Add(5*time.Second)) == nil && c.out.Encode(frame) == nil
}

func (c *channel) drainOld(ctx context.Context, ts []*tenant, k *kernel.NativeCore, request net.Conn) string {
	if err := c.out.Encode("promoted"); err != nil {
		fmt.Fprintln(request, err)
		request.Close()
		return "promotion_write"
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
			return "cancelled"
		case <-done:
			return "control_read"
		case <-ticker.C:
			if k.UpgradeBusy() {
				idle = 0
			} else {
				idle++
			}
			if idle >= 4 {
				return "idle"
			}
			traffic, online := k.DrainSnapshot()
			persistTraffic(ts, traffic)
			if !c.sendDrain(drainFrame{Online: online}) {
				return "snapshot_write"
			}
		}
	}
}

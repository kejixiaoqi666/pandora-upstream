package fwhelper

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// 助手的固定路径。规则文件由节点进程（pandora 用户）写，助手以 root 读；
// 上一份成功应用的规则存在助手自己的状态目录里（节点进程碰不到）；状态文件助手写、节点读。
const (
	DefaultRulesFile  = "/var/lib/pandora-native/defense/rules.json"
	DefaultStatusFile = "/var/lib/pandora-native/defense/status.json"
	// DefaultScannersFile 是助手导出的检测快照（被标记的来源与计数器），节点读它来上报。
	DefaultScannersFile = "/var/lib/pandora-native/defense/scanners.json"
	DefaultStateDir     = "/var/lib/pandora-native-defense"
	lastGoodName        = "last-good.json"
)

// Runner 是助手对 nft 的全部需求。
type Runner interface {
	// Snapshot 读出内核里已被标记的来源与几个计数器；表不存在时调用方不会调它。
	Snapshot(ctx context.Context) (Snapshot, error)
	// Check 干跑：脚本整体能不能被内核接受，不改任何东西（nft -c）。
	Check(ctx context.Context, script string) error
	// Apply 一次事务应用脚本：要么全部生效，要么全部不生效，失败时内核里原有的规则原封不动。
	Apply(ctx context.Context, script string) error
	// TableExists 报告 pandora_defense 表现在是否在内核里。
	TableExists(ctx context.Context) (bool, error)
}

// Status 是助手每次运行后写下的结果，节点据此回报面板。
type Status struct {
	At    time.Time `json:"at"`
	OK    bool      `json:"ok"`              // 最近一次尝试是否成功
	Error string    `json:"error,omitempty"` // 最近一次尝试的失败原因（成功时为空）
	// 从 Seq 起到 Inputs 描述的是内核里现在生效的那份规则；最近一次尝试被拒绝时沿用上一次成功的。
	Seq     uint64 `json:"seq"`
	Applied bool   `json:"applied"`          // 这次是否真的改了内核
	Source  string `json:"source,omitempty"` // rules / last-good
	Reset   bool   `json:"reset,omitempty"`  // 因集合类型对不上删表重建过（已标记的来源丢了）
	Enabled bool   `json:"enabled"`
	Served  int    `json:"served_ports"`
	Never   int    `json:"never_block"`
	Deny    int    `json:"deny"`
	// Inputs 是规则文件内容加本机监听端口的摘要：输入没变就不动内核（deny 的剩余时间由内核自己的计时走）。
	Inputs string `json:"inputs_sha256,omitempty"`
}

// Helper 是一次运行所需的全部依赖，便于测试替换。
type Helper struct {
	RulesFile    string
	StatusFile   string
	ScannersFile string
	StateDir     string
	Runner       Runner
	Now          func() time.Time
	// Listening 返回本机处于监听状态的 TCP 端口；失败时助手拒绝应用（宁可不动也不能把服务端口漏掉）。
	Listening func() ([]uint16, error)
}

// NewHelper 用默认路径与真实 nft 构造助手。
func NewHelper(r Runner) *Helper {
	return &Helper{
		RulesFile: DefaultRulesFile, StatusFile: DefaultStatusFile, ScannersFile: DefaultScannersFile, StateDir: DefaultStateDir,
		Runner: r, Now: time.Now, Listening: func() ([]uint16, error) { return ListeningTCPPorts("/proc") },
	}
}

// Run 读规则文件并应用。规则文件不合规是预期内的拒绝：写进状态、返回 nil（单元不算失败，内核里原有规则不动）；
// 只有读写状态文件这类自身故障才返回错误。
func (h *Helper) Run(ctx context.Context) error {
	now := h.Now().UTC()
	prev := h.readStatus()
	data, readErr := readLimited(h.RulesFile)
	var st Status
	var applyErr error
	switch {
	case readErr == nil:
		st, applyErr = h.applyBytes(ctx, now, prev, data, "rules")
	case errors.Is(readErr, os.ErrNotExist):
		// 节点没启用内核层（从没写过规则文件）：定时器每分钟都会来，什么都没有时安静地退出，不写状态也不报错。
		if exists, err := h.Runner.TableExists(ctx); err == nil && !exists {
			if _, err := os.Stat(filepath.Join(h.StateDir, lastGoodName)); errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
		applyErr = errors.New("规则文件不存在")
	default:
		applyErr = fmt.Errorf("读规则文件：%w", readErr)
	}
	if applyErr != nil {
		// 状态里的序号、条数、摘要描述「内核里现在的规则」，被拒绝时沿用上一次的；Error 说明这次为什么没换。
		st = prev
		st.At, st.OK, st.Applied, st.Reset, st.Error = now, false, false, false, applyErr.Error()
		// 内核里没有这张表（开机、被人手工删过）时，退回上一份成功应用的规则；表在就不动它。
		if exists, err := h.Runner.TableExists(ctx); err == nil && !exists {
			if last, err := readLimited(filepath.Join(h.StateDir, lastGoodName)); err == nil {
				fb, fbErr := h.applyBytes(ctx, now, prev, last, "last-good")
				if fbErr == nil {
					fb.Error = "新规则未应用，已退回上一份：" + applyErr.Error()
					st = fb
					st.OK = false
				}
			}
		}
	}
	if err := h.writeStatus(st); err != nil {
		return err
	}
	h.exportSnapshot(ctx, now)
	return nil
}

// applyBytes 校验、渲染并应用一份规则。成功返回描述「内核里现在是这份」的状态；失败返回错误，调用方沿用 prev 的描述。
func (h *Helper) applyBytes(ctx context.Context, now time.Time, prev Status, data []byte, source string) (Status, error) {
	rules, err := Parse(data)
	if err != nil {
		return Status{}, err
	}
	c, err := rules.Compile(now)
	if err != nil {
		return Status{}, err
	}
	var ports []uint16
	if c.Enabled {
		if ports, err = h.Listening(); err != nil {
			return Status{}, fmt.Errorf("读本机监听端口：%w", err)
		}
		c.Served = unionPorts(c.Served, ports)
	}
	sum := sha256.New()
	sum.Write(data)
	fmt.Fprintf(sum, "\n%v", c.Served)
	st := Status{
		At: now, Source: source, Seq: c.Seq, Enabled: c.Enabled, Inputs: hex.EncodeToString(sum.Sum(nil)),
		Served: len(c.Served), Never: len(c.Never4) + len(c.Never6), Deny: len(c.Deny4) + len(c.Deny6),
	}
	exists, err := h.Runner.TableExists(ctx)
	if err != nil {
		return Status{}, fmt.Errorf("查询 nft 表：%w", err)
	}
	// prev 描述的是内核里现在的规则（被拒绝的尝试不会改它），所以输入相同、表也在，就不用再动内核。
	if prev.Inputs == st.Inputs && exists == c.Enabled {
		st.OK = true
		return st, nil
	}
	script := Render(c)
	if err := h.Runner.Check(ctx, script); err != nil {
		// 已有的表和这一版助手的集合定义对不上：只在整体重建能通过干跑时才重建。
		reset := RenderReset(c)
		if err2 := h.Runner.Check(ctx, reset); err2 != nil {
			return Status{}, fmt.Errorf("nft 干跑失败：%w", err)
		}
		script, st.Reset = reset, true
	}
	if err := h.Runner.Apply(ctx, script); err != nil {
		return Status{}, fmt.Errorf("nft 应用失败（内核里原有规则未变）：%w", err)
	}
	st.OK, st.Applied = true, true
	if source == "rules" {
		// 内核已经换成了新规则；存不下 last-good 只影响以后的回退，记在状态里，不当作应用失败。
		if err := writeFileAtomic(filepath.Join(h.StateDir, lastGoodName), data, 0o600); err != nil {
			st.Error = "保存上一份成功规则失败：" + err.Error()
		}
	}
	return st, nil
}

func unionPorts(a []uint16, b []uint16) []uint16 {
	seen := map[uint16]bool{}
	var out []uint16
	for _, list := range [][]uint16{a, b} {
		for _, p := range list {
			if p != 0 && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (h *Helper) readStatus() Status {
	var st Status
	data, err := readLimited(h.StatusFile)
	if err != nil {
		return st
	}
	_ = json.Unmarshal(data, &st)
	return st
}

func (h *Helper) writeStatus(st Status) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// 状态不含机密，节点（pandora 用户）要读，所以 0644；助手的 UMask 是 0077，不显式设置会读不了。
	return writeFileAtomic(h.StatusFile, append(data, '\n'), 0o644)
}

// openParentRoot 拒绝父目录本身是符号链接的情况，并以 os.OpenRoot 锁定在该目录内，
// 防止 unprivileged 的 pandora 用户把防御目录替换成符号链接诱使 root 助手越出目录读写。
func openParentRoot(path string) (*os.Root, string, error) {
	dir := filepath.Dir(path)
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, "", bad("目录 %s 必须是真实目录", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	return root, filepath.Base(path), nil
}

func readLimited(path string) ([]byte, error) {
	root, base, err := openParentRoot(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	fi, err := root.Lstat(base)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, bad("%s 不是普通文件", base)
	}
	if fi.Size() > MaxFileBytes {
		return nil, bad("规则文件超过 %d 字节", MaxFileBytes)
	}
	f, err := root.OpenFile(base, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(fi, st) || !st.Mode().IsRegular() || st.Size() > MaxFileBytes {
		return nil, bad("%s 打开期间发生变化或非普通文件", base)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Nlink != 1 {
		return nil, bad("%s 存在额外硬链接", base)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileBytes {
		return nil, bad("规则文件超过 %d 字节", MaxFileBytes)
	}
	return data, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	// 不建目录：规则与状态所在目录归 pandora 用户，root 建出来节点就写不进去了；状态目录由 systemd 的 StateDirectory 建。
	root, base, err := openParentRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	var rb [8]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return err
	}
	tmpName := "." + base + ".tmp-" + hex.EncodeToString(rb[:])
	tmp, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpName, base); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func removeFileSafe(path string) error {
	root, base, err := openParentRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(base)
}

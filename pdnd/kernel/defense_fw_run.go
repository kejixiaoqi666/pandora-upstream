package kernel

// 内核层防火墙助手的节点侧运行循环（DEF-503）：合成规则文件并在内容变化时原子写出，读助手导出的检测快照把被标记的来源变成 syn_scan 信号。
//
// 节点主进程没有网络管理权限，也不碰 nft：它只写 rules.json（fwhelper.Rules，固定格式），读 status.json / scanners.json（助手写，0644）。
// 助手没装、目录写不了、文件被删，都只是内核层不工作，进程内的防御层照常（I2）。节点退出时不拆表：重启期间内核里的丢弃继续有效，
// 条目自己带 TTL，过期会自己消失。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeapi/defrules"

	"github.com/aegispanel/nodeagent/fwhelper"
)

const (
	fwTick = 5 * time.Second
	// fwMinWrite 是两次写规则文件的最小间隔：认证成功过的来源在变，没必要每次都让助手重新应用。
	fwMinWrite = 15 * time.Second
	// fwSnapshotStale 是快照多久没更新就算助手没在工作；助手的 timer 是 60 秒一次。
	fwSnapshotStale = 5 * time.Minute
	fwMaxSnapshot   = 4 << 20
	fwMaxFlagged    = 10000
)

var (
	fwWrites       atomic.Uint64
	fwWriteErrors  atomic.Uint64
	fwScanFlagged  atomic.Uint64
	fwSnapshotSeen atomic.Int64 // 最近一次读到的快照时间（unix 秒），0 表示没读到过
)

// 内核层状态码：节点把它放进防御上报（DefenseStats.kernel_fw），后台按码显示，所以取值是对外契约，改了要同改
// panel 的 node/service 白名单与前端 defense/logic.ts 的文案。空串表示没有桥接在跑（旧节点、非 Linux），面板显示「未知」。
const (
	// FWStateOff：defense.json 里没打开 kernel_fw，内核层不参与。
	FWStateOff = "off"
	// FWStateIdle：打开了 kernel_fw，但 L4、L5 都关着（或只观察到不丢），没有要下发的丢弃动作，助手被要求拆表。
	FWStateIdle = "idle"
	// FWStateOK：规则已写出、助手上次应用成功、检测快照新鲜。
	FWStateOK = "ok"
	// FWStateTruncated：认证来源超过助手放行名单上限，这一轮内核只标记不丢包。
	FWStateTruncated = "truncated"
	// FWStateHelperError：助手没能应用最新规则，内核里仍是上一份。
	FWStateHelperError = "helper_error"
	// FWStateNoHelper：规则文件写不了（助手没装或目录不可写）。
	FWStateNoHelper = "no_helper"
	// FWStateNoSnapshot：助手还没出过检测快照，或快照过期（助手可能没在运行）。
	FWStateNoSnapshot = "no_snapshot"
)

var fwState atomic.Pointer[string]

// FirewallStateNow 返回最近一轮桥接算出的内核层状态码；桥接没跑过时为空。
func FirewallStateNow() string {
	if p := fwState.Load(); p != nil {
		return *p
	}
	return ""
}

type fwBridge struct {
	rulesFile, statusFile, scannersFile string
	now                                 func() time.Time
	served                              func() []int
	good                                func() []netip.Addr
	entries                             func(now time.Time) []defrules.Entry
	emit                                func(netip.Addr)
	log                                 *slog.Logger

	seq       uint64
	last      []byte // 上次确认过的文件内容（seq 为 0 时的规范 JSON）
	lastWrite time.Time
	seen      map[netip.Addr]int // 来源 → 上次看到的标记剩余秒数；变大说明过期后又被重新标记
	lastSnap  time.Time
	warned    map[string]string
}

func newFWBridge(c *NativeCore, log *slog.Logger) *fwBridge {
	if log == nil {
		log = slog.Default()
	}
	b := &fwBridge{
		rulesFile:    fwhelper.DefaultRulesFile,
		statusFile:   fwhelper.DefaultStatusFile,
		scannersFile: fwhelper.DefaultScannersFile,
		now:          time.Now,
		served:       c.ServedTCPPorts,
		good:         goodSourceList,
		entries:      allRuleEntries,
		emit:         emitSynScan,
		log:          log,
	}
	b.init()
	return b
}

func (b *fwBridge) init() {
	b.seq = uint64(b.now().Unix())
	b.seen = map[netip.Addr]int{}
	b.warned = map[string]string{}
}

func emitSynScan(a netip.Addr) {
	defaultSourceGuard.signal(&net.TCPAddr{IP: a.AsSlice()}, ScenarioSynScan, "")
}

// allRuleEntries 汇总所有面板规则表里此刻没过期的条目。
func allRuleEntries(now time.Time) []defrules.Entry {
	tabs := activeRuleTables.Load()
	if tabs == nil {
		return nil
	}
	var out []defrules.Entry
	for _, t := range *tabs {
		out = append(out, t.Entries(now)...)
	}
	return out
}

// RunKernelFirewall 在 Linux 上周期性同步内核层规则与检测快照，直到 ctx 结束。配置里没打开 kernel_fw 时每一轮都只是一次原子读。
func (c *NativeCore) RunKernelFirewall(ctx context.Context, log *slog.Logger) {
	if runtime.GOOS != "linux" {
		return
	}
	b := newFWBridge(c, log)
	t := time.NewTicker(fwTick)
	defer t.Stop()
	for {
		b.tick()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tick 做一轮：任何 panic 都只丢这一轮，不影响节点（I2）。
func (b *fwBridge) tick() {
	defer func() {
		if r := recover(); r != nil {
			b.warnOnce("panic", "内核层桥接 panic，已跳过这一轮", "panic", r)
		}
	}()
	cfg := CurrentDefenseConfig()
	b.syncRules(cfg)
	if fwActive(cfg) {
		b.readStatus()
		b.readScanners()
	} else if len(b.seen) > 0 {
		b.seen = map[netip.Addr]int{}
	}
	st := b.state(cfg)
	fwState.Store(&st)
}

// state 把这一轮的结论归成一个状态码。顺序即严重程度：写不了文件 > 助手应用失败 > 放行名单被截断 > 还没有快照。
func (b *fwBridge) state(cfg *DefenseConfig) string {
	switch {
	case !cfg.KernelFW:
		return FWStateOff
	case !fwActive(cfg):
		return FWStateIdle
	case b.warned["write"] != "":
		return FWStateNoHelper
	case b.warned["helper"] != "":
		return FWStateHelperError
	case b.warned["neverblock-truncated"] != "":
		return FWStateTruncated
	case b.lastSnap.IsZero() || b.warned["snapshot"] != "":
		return FWStateNoSnapshot
	}
	return FWStateOK
}

// warnOnce 同一个键下同一条文案只记一次，恢复后（文案变为空）清掉。
func (b *fwBridge) warnOnce(key, msg string, args ...any) {
	if b.warned[key] == msg {
		return
	}
	b.warned[key] = msg
	if msg != "" {
		b.log.Warn(msg, args...)
	}
}

func canonicalRules(r fwhelper.Rules) []byte {
	r.Seq = 0
	data, _ := json.Marshal(r)
	return data
}

// syncRules 合成规则，内容与上次不同才写。关闭时：从没启用过且文件不存在就什么都不做；否则把文件改成 enabled=false，让助手拆表。
func (b *fwBridge) syncRules(cfg *DefenseConfig) {
	now := b.now()
	good := b.good()
	rules, truncated, overCover := buildFirewallRules(fwInputs{
		Cfg: cfg, Now: now, Served: b.served(), Good: good, Entries: b.entries(now),
	})
	// 认证来源多到装不进助手的放行名单时，buildFirewallRules 会把这一轮退化成只标记不丢。
	// 这必须让运维看得见：内核层此刻不再拦截，和「以为在拦」是两回事。
	if truncated {
		b.warnOnce("neverblock-truncated",
			"内核层放行名单已满：认证来源超过上限，本轮内核只标记不丢包（进程内防御不受影响）",
			"上限", fwhelper.MaxNeverBlock, "认证来源", len(good))
	} else {
		b.warnOnce("neverblock-truncated", "")
	}
	if overCover > 0 {
		b.warnOnce("deny-cover",
			"面板规则合计覆盖的地址太多，超出上限的部分不进内核层（进程内防御照常按全部规则处理）",
			"未进内核的条数", overCover, "IPv4 上限地址数", fwhelper.MaxDenyCover4, "IPv6 上限 /64 数", fwhelper.MaxDenyCover6)
	} else {
		b.warnOnce("deny-cover", "")
	}
	canon := canonicalRules(rules)
	if bytes.Equal(canon, b.last) {
		return
	}
	if !rules.Enabled && b.last == nil {
		data, err := os.ReadFile(b.rulesFile)
		if err != nil {
			b.last = canon // 没有文件，没有要拆的
			return
		}
		if old, perr := fwhelper.Parse(data); perr == nil && !old.Enabled {
			b.last = canon
			return
		}
	}
	if b.last != nil && !b.lastWrite.IsZero() && now.Sub(b.lastWrite) < fwMinWrite {
		return
	}
	b.seq++
	rules.Seq = b.seq
	data, err := json.Marshal(rules)
	if err != nil {
		return
	}
	if err := writeFileAtomic0600(b.rulesFile, data); err != nil {
		fwWriteErrors.Add(1)
		b.warnOnce("write", "内核层规则文件写不了，内核层暂不更新（助手没装或目录不可写）", "path", b.rulesFile, "err", err)
		return
	}
	b.warnOnce("write", "")
	fwWrites.Add(1)
	b.last, b.lastWrite = canon, now
	if rules.Enabled {
		b.log.Info("内核层规则已更新", "seq", rules.Seq, "never_block", len(rules.NeverBlock), "deny", len(rules.Deny),
			"served_ports", len(rules.ServedPorts), "scan", rules.Scan.Enabled)
	} else {
		b.log.Info("内核层已关闭，通知助手拆表", "seq", rules.Seq)
	}
}

func writeFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".rules-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func readLimitedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("文件超过大小上限")
	}
	return data, nil
}

// readStatus 看助手上一次应用的结果：失败时记一条（同一条错误只记一次）。助手没跑过（文件不存在）不算错。
func (b *fwBridge) readStatus() {
	data, err := readLimitedFile(b.statusFile, 64<<10)
	if err != nil {
		return
	}
	var st fwhelper.Status
	if json.Unmarshal(data, &st) != nil {
		return
	}
	if st.OK {
		b.warnOnce("helper", "")
		return
	}
	b.warnOnce("helper", "内核层助手没能应用最新规则（内核里仍是上一份）", "seq", st.Seq, "applied", st.Applied, "source", st.Source, "err", st.Error)
}

// readScanners 读检测快照，把新出现的被标记来源各发一条 syn_scan 信号。快照没更新（at 相同）不重复处理；
// at 太旧说明助手没在工作，记一条提示。
func (b *fwBridge) readScanners() {
	data, err := readLimitedFile(b.scannersFile, fwMaxSnapshot)
	if err != nil {
		return
	}
	var snap fwhelper.Snapshot
	if json.Unmarshal(data, &snap) != nil || snap.At.IsZero() {
		return
	}
	now := b.now()
	if age := now.Sub(snap.At); age > fwSnapshotStale || age < -time.Minute {
		b.warnOnce("snapshot", "内核层检测快照过期，助手可能没在运行", "at", snap.At.UTC().Format(time.RFC3339))
		return
	}
	b.warnOnce("snapshot", "")
	fwSnapshotSeen.Store(snap.At.Unix())
	if snap.At.Equal(b.lastSnap) {
		return
	}
	b.lastSnap = snap.At
	flagged := snap.Flagged
	if len(flagged) > fwMaxFlagged {
		flagged = flagged[:fwMaxFlagged]
	}
	next := make(map[netip.Addr]int, len(flagged))
	fresh := 0
	for _, f := range flagged {
		a, ok := parseFlaggedAddr(f.Addr)
		if !ok {
			continue
		}
		next[a] = f.ExpiresSec
		if prev, known := b.seen[a]; known && f.ExpiresSec <= prev {
			continue
		}
		fresh++
		b.emit(a)
	}
	b.seen = next
	if fresh > 0 {
		fwScanFlagged.Add(uint64(fresh))
		b.log.Info("内核层标记了端口扫描来源", "新增", fresh, "当前被标记", len(next), "累计", fwScanFlagged.Load())
	}
}

// parseFlaggedAddr 解析快照里的来源：IPv4 地址，或 IPv6 /64 的网络地址（可带或不带 /64）。
func parseFlaggedAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSuffix(strings.TrimSpace(s), "/64")
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, false
	}
	a = a.Unmap()
	if a.IsUnspecified() || a.IsMulticast() {
		return netip.Addr{}, false
	}
	return normalizeKey(a), true
}

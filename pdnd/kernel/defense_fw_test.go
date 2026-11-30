package kernel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeapi/defrules"

	"github.com/aegispanel/nodeagent/fwhelper"
)

var fwNow = time.Unix(1_800_000_000, 0)

func fwCfg(l4, l5 DefenseMode) *DefenseConfig {
	c := localEnforceConfig()
	c.KernelFW = true
	c.Levels[LevelL4], c.Levels[LevelL5] = l4, l5
	return &c
}

func fwEntry(id uint64, level uint8, prefix string, ttl time.Duration, reason uint16) defrules.Entry {
	return defrules.Entry{ID: id, Level: level, Prefix: netip.MustParsePrefix(prefix), Reason: reason, Deadline: fwNow.Add(ttl)}
}

func fwBuild(cfg *DefenseConfig, mut func(*fwInputs)) fwhelper.Rules {
	r, _ := fwBuildWithTruncation(cfg, mut)
	return r
}

func fwBuildWithTruncation(cfg *DefenseConfig, mut func(*fwInputs)) (fwhelper.Rules, bool) {
	in := fwInputs{Cfg: cfg, Now: fwNow, Served: []int{443, 8443}}
	if mut != nil {
		mut(&in)
	}
	r, truncated, _ := buildFirewallRules(in)
	return r, truncated
}

func TestFirewallRulesInactiveWhenSwitchedOff(t *testing.T) {
	cases := map[string]*DefenseConfig{
		"kernel_fw 没开":  func() *DefenseConfig { c := fwCfg(DefenseEnforce, DefenseEnforce); c.KernelFW = false; return c }(),
		"总开关 off":       func() *DefenseConfig { c := fwCfg(DefenseEnforce, DefenseEnforce); c.Master = DefenseOff; return c }(),
		"L4 与 L5 都 off": fwCfg(DefenseOff, DefenseOff),
	}
	for name, cfg := range cases {
		r := fwBuild(cfg, func(in *fwInputs) {
			in.Good = []netip.Addr{netip.MustParseAddr("198.51.100.9")}
			in.Entries = []defrules.Entry{fwEntry(1, 4, "203.0.113.0/24", time.Hour, 0)}
		})
		if r.Enabled || len(r.Deny) != 0 || len(r.NeverBlock) != 0 || len(r.ServedPorts) != 0 || r.Scan.Enabled {
			t.Errorf("%s：不该启用，得到 %+v", name, r)
		}
		if r.Version != fwhelper.Version {
			t.Errorf("%s：关闭的文件也要带版本号，得到 %d", name, r.Version)
		}
	}
}

func TestFirewallRulesModeMapping(t *testing.T) {
	ents := []defrules.Entry{
		fwEntry(1, 4, "203.0.113.0/24", time.Hour, 0),
		fwEntry(2, 5, "198.51.100.0/24", time.Hour, 0),
	}
	with := func(in *fwInputs) { in.Entries = ents }

	// L4 monitor：扫描只标记（扫描判定在哪一级都不丢），L4 规则不进内核
	r := fwBuild(fwCfg(DefenseMonitor, DefenseMonitor), with)
	if !r.Enabled || !r.Scan.Enabled || len(r.Deny) != 0 {
		t.Errorf("monitor：应只标记，得到 %+v", r)
	}
	// L4 enforce、L5 off：L4 单独就够启用
	r = fwBuild(fwCfg(DefenseEnforce, DefenseOff), with)
	if !r.Enabled || len(r.Deny) != 1 || r.Deny[0].Prefix != "203.0.113.0/24" {
		t.Errorf("L5 off 不该影响 L4：%+v", r)
	}
	// L4 enforce、L5 monitor：只有 L4 规则进内核
	r = fwBuild(fwCfg(DefenseEnforce, DefenseMonitor), with)
	if len(r.Deny) != 1 || r.Deny[0].Prefix != "203.0.113.0/24" {
		t.Errorf("L4 enforce：%+v", r)
	}
	// L4 monitor、L5 enforce：L5 规则进内核
	r = fwBuild(fwCfg(DefenseMonitor, DefenseEnforce), with)
	if len(r.Deny) != 1 || r.Deny[0].Prefix != "198.51.100.0/24" {
		t.Errorf("L5 enforce：%+v", r)
	}
	// L4 off、L5 enforce：扫描判定关掉，L5 照常
	r = fwBuild(fwCfg(DefenseOff, DefenseEnforce), with)
	if !r.Enabled || r.Scan.Enabled || len(r.Deny) != 1 {
		t.Errorf("L4 off：%+v", r)
	}
	// 总开关压低：master monitor 时各级最多 monitor
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.Master = DefenseMonitor
	r = fwBuild(cfg, with)
	if len(r.Deny) != 0 {
		t.Errorf("总开关 monitor 应压住 enforce：%+v", r)
	}
}

func TestFirewallDenyFiltering(t *testing.T) {
	ents := []defrules.Entry{
		fwEntry(1, 4, "203.0.113.0/24", time.Hour, 0),
		fwEntry(2, 4, "203.0.114.0/24", time.Hour, defrules.ReasonObserve), // 只观察
		fwEntry(3, 4, "203.0.115.0/24", -time.Second, 0),                   // 已过期
		fwEntry(4, 3, "203.0.116.0/24", time.Hour, 0),                      // 不是 L4/L5
		fwEntry(5, 5, "2001:db8:1:2::/64", 2*time.Hour, 0),
		fwEntry(6, 4, "203.0.117.0/24", 0, 0), // 到期时刻正好是现在：已过期
	}
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.Levels[LevelL3] = DefenseEnforce // 即使 L3 也是 enforce，L3 的条目也不进内核
	r := fwBuild(cfg, func(in *fwInputs) { in.Entries = ents })
	got := map[string]int64{}
	for _, d := range r.Deny {
		got[d.Prefix] = d.ExpiresUnix
	}
	if len(got) != 2 || got["203.0.113.0/24"] != fwNow.Add(time.Hour).Unix() || got["2001:db8:1:2::/64"] != fwNow.Add(2*time.Hour).Unix() {
		t.Fatalf("只该有 L4 的 203.0.113.0/24 与 L5 的 v6 /64：%v", got)
	}
}

func TestFirewallDenyOverCapKeepsLatestExpiry(t *testing.T) {
	var ents []defrules.Entry
	for i := 0; i < fwhelper.MaxDeny+25; i++ {
		ents = append(ents, defrules.Entry{
			ID: uint64(i + 1), Level: 4, Prefix: netip.PrefixFrom(netip.AddrFrom4([4]byte{10 + byte(i>>16), byte(i >> 8), byte(i), 0}), 24).Masked(),
			Deadline: fwNow.Add(time.Hour + time.Duration(i)*time.Second),
		})
	}
	r := fwBuild(fwCfg(DefenseEnforce, DefenseEnforce), func(in *fwInputs) { in.Entries = ents })
	if len(r.Deny) != fwhelper.MaxDeny {
		t.Fatalf("应截到上限 %d，得到 %d", fwhelper.MaxDeny, len(r.Deny))
	}
	oldest := fwNow.Add(time.Hour).Unix()
	for _, d := range r.Deny {
		if d.ExpiresUnix < oldest+25 {
			t.Fatalf("到期最早的 25 条应被舍弃，却还有 %v", d)
		}
	}
}

// 合计覆盖面超过助手上限（IPv4 16 个 /8）时，到期最早的那些不进内核，个数报给调用方记日志；结果助手必须认。
func TestFirewallDenyCoverCapKeepsLatestExpiry(t *testing.T) {
	var ents []defrules.Entry
	for i := 0; i < 20; i++ { // 20 个 /8，第 i 个晚 i 秒到期
		ents = append(ents, defrules.Entry{ID: uint64(i + 1), Level: 4, Prefix: netip.PrefixFrom(netip.AddrFrom4([4]byte{11 + byte(i), 0, 0, 0}), 8),
			Deadline: fwNow.Add(time.Hour + time.Duration(i)*time.Second)})
	}
	ents = append(ents, fwEntry(99, 4, "203.0.113.0/24", 2*time.Hour, 0)) // 最晚到期的小网段
	r, _, over := buildFirewallRules(fwInputs{Cfg: fwCfg(DefenseEnforce, DefenseEnforce), Now: fwNow, Served: []int{443}, Entries: ents})
	if over != 5 {
		t.Fatalf("应有 5 条不进内核（/24 占了一点，只放得下 15 个 /8），得到 %d", over)
	}
	kept := map[string]bool{}
	for _, d := range r.Deny {
		kept[d.Prefix] = true
	}
	if len(r.Deny) != 16 || !kept["203.0.113.0/24"] || !kept["30.0.0.0/8"] || kept["15.0.0.0/8"] || !kept["16.0.0.0/8"] {
		t.Fatalf("应留到期最晚的：%v", r.Deny)
	}
	if _, err := r.Compile(fwNow); err != nil {
		t.Fatalf("截过之后助手必须认：%v", err)
	}
}

func TestFirewallNeverBlock(t *testing.T) {
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.NeverBlock = []netip.Prefix{
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("2000::/3"),   // 放行名单可以比丢弃的下限宽
		netip.MustParsePrefix("10.0.0.0/8"), // 与固定网段重复
		netip.MustParsePrefix("203.0.113.5/32"),
	}
	good := []netip.Addr{
		netip.MustParseAddr("198.51.100.9"),
		netip.MustParseAddr("2001:db8:1:2::"),
		netip.MustParseAddr("::ffff:198.51.100.10"), // 带映射的写法
		netip.MustParseAddr("198.51.100.9"),         // 重复
	}
	r := fwBuild(cfg, func(in *fwInputs) { in.Good = good })
	set := map[string]bool{}
	for _, p := range r.NeverBlock {
		if set[p] {
			t.Errorf("never-block 里有重复项 %s", p)
		}
		set[p] = true
	}
	for _, want := range []string{
		"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "::1/128", "fc00::/7", "fe80::/10",
		"192.0.2.0/24", "203.0.113.5/32", "198.51.100.9/32", "198.51.100.10/32", "2001:db8:1:2::/64",
		"0.0.0.0/8", "224.0.0.0/4", "ff00::/8", "2000::/3",
	} {
		if !set[want] {
			t.Errorf("never-block 缺 %s：%v", want, r.NeverBlock)
		}
	}
	if _, err := r.Compile(fwNow); err != nil {
		t.Fatalf("合成的文件助手必须认：%v", err)
	}
}

func TestFirewallNeverBlockCapAndOrder(t *testing.T) {
	var good []netip.Addr
	for i := 0; i < fwhelper.MaxNeverBlock+500; i++ {
		good = append(good, netip.AddrFrom4([4]byte{11 + byte(i>>16), byte(i >> 8), byte(i), 7}))
	}
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.NeverBlock = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	r := fwBuild(cfg, func(in *fwInputs) { in.Good = good })
	if len(r.NeverBlock) != fwhelper.MaxNeverBlock {
		t.Fatalf("应正好截到 %d，得到 %d", fwhelper.MaxNeverBlock, len(r.NeverBlock))
	}
	have := map[string]bool{}
	for _, p := range r.NeverBlock {
		have[p] = true
	}
	if !have["192.0.2.0/24"] || !have["10.0.0.0/8"] {
		t.Fatal("固定网段与本机配置必须先于认证来源占名额")
	}
	// 洗牌后同样的输入得到同样的输出
	rev := append([]netip.Addr(nil), good...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	r2 := fwBuild(cfg, func(in *fwInputs) { in.Good = rev })
	if !bytes.Equal(canonicalRules(r), canonicalRules(r2)) {
		t.Fatal("输入顺序不同不该影响输出")
	}
	if _, err := r.Compile(fwNow); err != nil {
		t.Fatalf("满额的文件助手必须认：%v", err)
	}
}

// 放行名单装不下全部认证来源时，内核层必须整层退化成「只标记、不丢包」：
// 被挤掉的那些来源在内核里没有豁免，而 deny 照样会丢它们的新连接，那就违反 I1
// （认证成功过的来源不该被打断）。宁可这一刻不拦，也不能赌溢出的是哪些来源。
func TestFirewallNeverBlockOverflowFailsSafe(t *testing.T) {
	var good []netip.Addr
	for i := 0; i < fwhelper.MaxNeverBlock+1; i++ {
		good = append(good, netip.AddrFrom4([4]byte{11 + byte(i>>16), byte(i >> 8), byte(i), 7}))
	}
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	ents := []defrules.Entry{fwEntry(1, 4, "203.0.113.0/24", time.Hour, 0)}
	r, truncated := fwBuildWithTruncation(cfg, func(in *fwInputs) {
		in.Good = good
		in.Entries = ents
	})
	if !truncated {
		t.Fatal("超出上限应报告截断")
	}
	if len(r.Deny) != 0 {
		t.Errorf("截断时不该下发任何 deny 规则，得到 %v", r.Deny)
	}
	if len(r.NeverBlock) != fwhelper.MaxNeverBlock {
		t.Errorf("放行名单仍应写满上限，得到 %d", len(r.NeverBlock))
	}
	if _, err := r.Compile(fwNow); err != nil {
		t.Fatalf("退化后的文件助手必须认：%v", err)
	}

	// 刚好放得下（固定网段 + 配置条目 + 认证来源）时不该退化。
	exact := fwhelper.MaxNeverBlock - len(fwAlwaysNever) - 1
	good = good[:exact]
	cfg.NeverBlock = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	r, truncated = fwBuildWithTruncation(cfg, func(in *fwInputs) {
		in.Good = good
		in.Entries = ents
	})
	if truncated {
		t.Fatal("刚好放得下不该报告截断")
	}
	if len(r.Deny) != 1 {
		t.Errorf("没溢出时应照常丢包：deny=%v", r.Deny)
	}
}

func TestFirewallServedPorts(t *testing.T) {
	r := fwBuild(fwCfg(DefenseEnforce, DefenseEnforce), func(in *fwInputs) { in.Served = []int{8443, 443, 443} })
	if len(r.ServedPorts) != 3 || r.ServedPorts[0] != 443 {
		t.Errorf("端口排序（去重由助手做）：%v", r.ServedPorts)
	}
	// 没有任何服务端口：扫描判定必须关，否则每个 SYN 都会被当成打到没监听的端口
	r = fwBuild(fwCfg(DefenseEnforce, DefenseEnforce), func(in *fwInputs) { in.Served = nil })
	if r.Scan.Enabled {
		t.Error("没有服务端口时不能开扫描判定")
	}
	if _, err := r.Compile(fwNow); err != nil {
		t.Fatalf("助手必须认：%v", err)
	}
	r = fwBuild(fwCfg(DefenseEnforce, DefenseEnforce), func(in *fwInputs) {
		in.Served = nil
		for i := 1; i <= fwhelper.MaxServedPorts+10; i++ {
			in.Served = append(in.Served, i)
		}
	})
	if len(r.ServedPorts) != fwhelper.MaxServedPorts {
		t.Errorf("端口数应截到 %d：%d", fwhelper.MaxServedPorts, len(r.ServedPorts))
	}
}

func TestFirewallRulesAreDeterministic(t *testing.T) {
	ents := []defrules.Entry{
		fwEntry(1, 4, "203.0.113.0/24", time.Hour, 0),
		fwEntry(2, 4, "198.51.100.0/24", time.Hour, 0),
		fwEntry(3, 5, "192.0.2.0/24", 2*time.Hour, 0),
	}
	// 同一个起始地址、不同长度、同一到期时刻的两条：输入顺序不同也不能影响输出
	ents = append(ents, fwEntry(4, 4, "10.0.0.0/8", time.Hour, 0), fwEntry(5, 4, "10.0.0.0/16", time.Hour, 0))
	rev := []defrules.Entry{ents[4], ents[3], ents[2], ents[1], ents[0]}
	a := canonicalRules(fwBuild(fwCfg(DefenseEnforce, DefenseEnforce), func(in *fwInputs) { in.Entries = ents }))
	b := canonicalRules(fwBuild(fwCfg(DefenseEnforce, DefenseEnforce), func(in *fwInputs) { in.Entries = rev; in.Now = fwNow.Add(1500 * time.Millisecond) }))
	if !bytes.Equal(a, b) {
		t.Fatalf("同一份规则每次合成要完全一致（时间抖动、顺序都不该影响）：\n%s\n%s", a, b)
	}
}

// --- 运行循环 ---

type fwHarness struct {
	t       *testing.T
	b       *fwBridge
	dir     string
	now     time.Time
	served  []int
	good    []netip.Addr
	entries []defrules.Entry
	emitted []netip.Addr
	logs    *bytes.Buffer
}

func newFWHarness(t *testing.T) *fwHarness {
	t.Helper()
	dir := t.TempDir()
	h := &fwHarness{t: t, dir: dir, now: fwNow, served: []int{443}, logs: &bytes.Buffer{}}
	h.b = &fwBridge{
		rulesFile:    filepath.Join(dir, "rules.json"),
		statusFile:   filepath.Join(dir, "status.json"),
		scannersFile: filepath.Join(dir, "scanners.json"),
		now:          func() time.Time { return h.now },
		served:       func() []int { return h.served },
		good:         func() []netip.Addr { return h.good },
		entries:      func(time.Time) []defrules.Entry { return h.entries },
		emit:         func(a netip.Addr) { h.emitted = append(h.emitted, a) },
		log:          slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	h.b.init()
	return h
}

func (h *fwHarness) rules() fwhelper.Rules {
	h.t.Helper()
	data, err := os.ReadFile(h.b.rulesFile)
	if err != nil {
		h.t.Fatalf("读规则文件：%v", err)
	}
	r, err := fwhelper.Parse(data)
	if err != nil {
		h.t.Fatalf("助手必须认写出的文件：%v", err)
	}
	return *r
}

func (h *fwHarness) exists() bool {
	_, err := os.Stat(h.b.rulesFile)
	return err == nil
}

func (h *fwHarness) setCfg(cfg *DefenseConfig) {
	h.t.Helper()
	withDefense(h.t, nil, func(c *DefenseConfig) { *c = *cfg })
}

func TestFirewallBridgeDisabledWritesNothing(t *testing.T) {
	h := newFWHarness(t)
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.KernelFW = false
	h.setCfg(cfg)
	h.b.tick()
	h.now = h.now.Add(time.Minute)
	h.b.tick()
	if h.exists() {
		t.Fatal("没打开 kernel_fw 就不该创建任何文件")
	}
	entries, _ := os.ReadDir(h.dir)
	if len(entries) != 0 {
		t.Fatalf("目录里不该有临时文件：%v", entries)
	}
}

func TestFirewallBridgeWritesAtomicallyAndOnlyOnChange(t *testing.T) {
	h := newFWHarness(t)
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	h.entries = []defrules.Entry{fwEntry(1, 4, "203.0.113.0/24", time.Hour, 0)}
	before := fwWrites.Load()
	h.b.tick()
	if !h.exists() {
		t.Fatal("应写出规则文件")
	}
	st, _ := os.Stat(h.b.rulesFile)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("规则文件权限应是 0600，得到 %v", st.Mode().Perm())
	}
	r := h.rules()
	if !r.Enabled || r.Seq == 0 || len(r.Deny) != 1 {
		t.Fatalf("内容不对：%+v", r)
	}
	first := r.Seq
	if tmps, _ := filepath.Glob(filepath.Join(h.dir, ".rules-*")); len(tmps) != 0 {
		t.Fatalf("不该留临时文件：%v", tmps)
	}

	// 没变化：不重写
	h.now = fwNow.Add(fwTick)
	h.b.tick()
	if h.rules().Seq != first || fwWrites.Load() != before+1 {
		t.Fatal("内容没变不该重写")
	}

	// 变了但离上次写不到 fwMinWrite：先等；到整整 fwMinWrite 就写
	h.entries = append(h.entries, fwEntry(2, 4, "198.51.100.0/24", time.Hour, 0))
	h.now = fwNow.Add(fwMinWrite - time.Second)
	h.b.tick()
	if h.rules().Seq != first {
		t.Fatal("两次写之间要隔开 fwMinWrite")
	}
	h.now = fwNow.Add(fwMinWrite)
	h.b.tick()
	r = h.rules()
	if r.Seq != first+1 || len(r.Deny) != 2 {
		t.Fatalf("到间隔后应写出新内容：%+v", r)
	}
}

func TestFirewallBridgeDisableTearsDown(t *testing.T) {
	h := newFWHarness(t)
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	h.b.tick()
	if !h.rules().Enabled {
		t.Fatal("应先是启用")
	}
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.KernelFW = false
	SetDefenseConfig(*cfg)
	h.now = h.now.Add(time.Minute)
	h.b.tick()
	r := h.rules()
	if r.Enabled || len(r.Deny) != 0 {
		t.Fatalf("关闭后文件应是 enabled=false：%+v", r)
	}
	seq := r.Seq
	h.now = h.now.Add(time.Minute)
	h.b.tick()
	if h.rules().Seq != seq {
		t.Fatal("已经关了不该反复写")
	}
}

func TestFirewallBridgeDisabledAfterRestartTearsDownOldFile(t *testing.T) {
	h := newFWHarness(t)
	old := fwBuild(fwCfg(DefenseEnforce, DefenseEnforce), nil)
	old.Seq = 5
	data, _ := json.Marshal(old)
	if err := os.WriteFile(h.b.rulesFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.KernelFW = false
	h.setCfg(cfg)
	h.b.tick()
	if h.rules().Enabled {
		t.Fatal("上个进程留下的启用文件，关闭时要改成 enabled=false，否则内核层关不掉")
	}
	// 文件已经是关闭的：不写
	h2 := newFWHarness(t)
	h2.setCfg(cfg)
	disabled, _ := json.Marshal(fwhelper.Rules{Version: 1, Seq: 9, ServedPorts: []int{}, NeverBlock: []string{}, Deny: []fwhelper.Deny{}})
	if err := os.WriteFile(h2.b.rulesFile, disabled, 0o600); err != nil {
		t.Fatal(err)
	}
	before := fwWrites.Load()
	h2.b.tick()
	if fwWrites.Load() != before {
		t.Fatal("文件已是关闭状态，不该再写")
	}
}

func TestFirewallBridgeWriteFailureIsQuiet(t *testing.T) {
	h := newFWHarness(t)
	h.b.rulesFile = filepath.Join(h.dir, "no-such-dir", "rules.json")
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	errs := fwWriteErrors.Load()
	h.b.tick()
	h.now = h.now.Add(time.Minute)
	h.b.tick()
	if fwWriteErrors.Load() != errs+2 {
		t.Fatalf("每轮都应重试并计错：%d → %d", errs, fwWriteErrors.Load())
	}
	if n := strings.Count(h.logs.String(), "规则文件写不了"); n != 1 {
		t.Fatalf("同一个错误只记一次，实际 %d 次：%s", n, h.logs.String())
	}
	// 目录出现后恢复
	if err := os.Mkdir(filepath.Join(h.dir, "no-such-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(time.Minute)
	h.b.tick()
	if !h.exists() {
		t.Fatal("目录可写后应恢复")
	}
	// 恢复之后再失败，要能再记一次
	if err := os.RemoveAll(filepath.Join(h.dir, "no-such-dir")); err != nil {
		t.Fatal(err)
	}
	h.entries = []defrules.Entry{fwEntry(1, 4, "203.0.113.0/24", time.Hour, 0)}
	h.now = h.now.Add(time.Minute)
	h.b.tick()
	if n := strings.Count(h.logs.String(), "规则文件写不了"); n != 2 {
		t.Fatalf("恢复后再失败应再记一次，实际 %d 次", n)
	}
}

// 写失败（这里是目标路径被一个非空目录占着，rename 会失败）时不能留下临时文件。
func TestFirewallBridgeLeavesNoTempFileOnFailure(t *testing.T) {
	h := newFWHarness(t)
	blocker := filepath.Join(h.dir, "rules.json")
	if err := os.MkdirAll(filepath.Join(blocker, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	errs := fwWriteErrors.Load()
	h.b.tick()
	if fwWriteErrors.Load() != errs+1 {
		t.Fatalf("应记一次写失败：%d → %d", errs, fwWriteErrors.Load())
	}
	if tmps, _ := filepath.Glob(filepath.Join(h.dir, ".rules-*")); len(tmps) != 0 {
		t.Fatalf("失败后不该留临时文件：%v", tmps)
	}
}

func (h *fwHarness) writeSnapshot(at time.Time, flagged ...fwhelper.FlaggedSource) {
	h.t.Helper()
	snap := fwhelper.Snapshot{At: at, Flagged: flagged}
	data, err := json.Marshal(snap)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.b.scannersFile, data, 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func fl(addr string, expires int) fwhelper.FlaggedSource {
	return fwhelper.FlaggedSource{Addr: addr, ExpiresSec: expires, TimeoutSec: 600}
}

func TestFirewallBridgeEmitsSynScanOncePerFlag(t *testing.T) {
	h := newFWHarness(t)
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	h.writeSnapshot(h.now, fl("198.51.100.7", 590), fl("2001:db8:1:2::", 590))
	h.b.tick()
	if len(h.emitted) != 2 {
		t.Fatalf("两个新来源各一条：%v", h.emitted)
	}

	// 同一份快照再读：不重复
	h.now = h.now.Add(fwTick)
	h.b.tick()
	if len(h.emitted) != 2 {
		t.Fatalf("同一份快照不能重复发：%v", h.emitted)
	}

	// 新快照，已有来源剩余时间变小：同一个标记，不重复；新来源发一条
	h.now = h.now.Add(time.Minute)
	h.writeSnapshot(h.now, fl("198.51.100.7", 530), fl("2001:db8:1:2::", 530), fl("203.0.113.5", 600))
	h.b.tick()
	if len(h.emitted) != 3 || h.emitted[2] != netip.MustParseAddr("203.0.113.5") {
		t.Fatalf("只该多一条新来源：%v", h.emitted)
	}

	// 来源标记过期消失，之后又被重新标记（剩余时间回到满值）：算新的一次
	h.now = h.now.Add(time.Minute)
	h.writeSnapshot(h.now, fl("203.0.113.5", 540))
	h.b.tick()
	h.now = h.now.Add(time.Minute)
	h.writeSnapshot(h.now, fl("198.51.100.7", 600), fl("203.0.113.5", 480))
	h.b.tick()
	if len(h.emitted) != 4 || h.emitted[3] != netip.MustParseAddr("198.51.100.7") {
		t.Fatalf("消失后重新出现的算一次新标记：%v", h.emitted)
	}

	// 没消失但剩余时间变大（过期边界被重新标记）：也算新的一次
	h.now = h.now.Add(time.Minute)
	h.writeSnapshot(h.now, fl("198.51.100.7", 600), fl("203.0.113.5", 590))
	h.b.tick()
	if len(h.emitted) != 5 || h.emitted[4] != netip.MustParseAddr("203.0.113.5") {
		t.Fatalf("剩余时间变大说明被重新标记：%v", h.emitted)
	}

	// 新快照但剩余时间相同（助手一秒内导出了两次）：还是同一个标记
	h.now = h.now.Add(time.Second)
	h.writeSnapshot(h.now, fl("198.51.100.7", 600), fl("203.0.113.5", 590))
	h.b.tick()
	if len(h.emitted) != 5 {
		t.Fatalf("剩余时间相同不能重复发：%v", h.emitted)
	}
}

func TestFirewallBridgeSnapshotValidation(t *testing.T) {
	h := newFWHarness(t)
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))

	// 太旧：助手没在工作，不处理，只提示一次
	h.writeSnapshot(h.now.Add(-fwSnapshotStale-time.Second), fl("198.51.100.7", 500))
	h.b.tick()
	h.b.tick()
	if len(h.emitted) != 0 {
		t.Fatalf("过期快照不能发信号：%v", h.emitted)
	}
	if n := strings.Count(h.logs.String(), "快照过期"); n != 1 {
		t.Fatalf("过期提示只记一次，实际 %d", n)
	}
	// 刚好在期限内：处理
	h.now = h.now.Add(time.Minute)
	h.writeSnapshot(h.now.Add(-fwSnapshotStale), fl("198.51.100.7", 500))
	h.b.tick()
	if len(h.emitted) != 1 {
		t.Fatalf("刚好 %v 以内的快照应处理：%v", fwSnapshotStale, h.emitted)
	}
	// 来自未来很久的时间戳：不信
	h.now = h.now.Add(time.Minute)
	h.writeSnapshot(h.now.Add(2*time.Minute), fl("203.0.113.1", 500))
	h.b.tick()
	if len(h.emitted) != 1 {
		t.Fatalf("时间戳超前不能信：%v", h.emitted)
	}

	// 坏文件、坏地址、空地址：忽略
	h.now = h.now.Add(time.Minute)
	if err := os.WriteFile(h.b.scannersFile, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.b.tick()
	h.now = h.now.Add(time.Minute)
	h.writeSnapshot(h.now, fl("not-an-ip", 500), fl("", 500), fl("0.0.0.0", 500), fl("224.0.0.1", 500), fl("fe80::1%eth0", 500), fl("2001:db8:9:9::/64", 500))
	h.b.tick()
	if len(h.emitted) != 2 || h.emitted[1] != netip.MustParseAddr("2001:db8:9:9::") {
		t.Fatalf("只该多出带 /64 后缀的 IPv6 网络地址一条：%v", h.emitted)
	}

	// 时间戳超前正好 1 分钟：时钟略有偏差时仍接受
	h.now = h.now.Add(time.Minute)
	h.writeSnapshot(h.now.Add(time.Minute), fl("203.0.113.2", 500))
	h.b.tick()
	if len(h.emitted) != 3 {
		t.Fatalf("超前 1 分钟以内应接受：%v", h.emitted)
	}

	// 快照文件超过大小上限：整个忽略（时间戳要与上一份不同，否则会被「同一份快照」跳过而测不到大小上限）
	h.now = h.now.Add(2 * time.Minute)
	big := append([]byte(`{"at":"`+h.now.UTC().Format(time.RFC3339)+`","flagged":[{"addr":"203.0.113.3","expires_sec":500,"timeout_sec":600}]}`), bytes.Repeat([]byte(" "), fwMaxSnapshot)...)
	if err := os.WriteFile(h.b.scannersFile, big, 0o644); err != nil {
		t.Fatal(err)
	}
	h.b.tick()
	if len(h.emitted) != 3 {
		t.Fatalf("超过 %d 字节的快照不能处理：%v", fwMaxSnapshot, h.emitted)
	}
}

func TestFirewallBridgeIgnoresSnapshotWhenInactive(t *testing.T) {
	h := newFWHarness(t)
	cfg := fwCfg(DefenseEnforce, DefenseEnforce)
	cfg.KernelFW = false
	h.setCfg(cfg)
	h.writeSnapshot(h.now, fl("198.51.100.7", 500))
	h.b.tick()
	if len(h.emitted) != 0 {
		t.Fatalf("内核层没打开就不读快照：%v", h.emitted)
	}
}

func TestFirewallBridgeReportsHelperFailureOnce(t *testing.T) {
	h := newFWHarness(t)
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	bad, _ := json.Marshal(fwhelper.Status{At: h.now, OK: false, Error: "规则文件不合规: 比如这里", Seq: 3, Applied: false, Source: "rules"})
	if err := os.WriteFile(h.b.statusFile, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	h.b.tick()
	h.b.tick()
	if n := strings.Count(h.logs.String(), "没能应用最新规则"); n != 1 {
		t.Fatalf("同一个失败只记一次，实际 %d：%s", n, h.logs.String())
	}
	ok, _ := json.Marshal(fwhelper.Status{At: h.now, OK: true, Applied: true, Seq: 4})
	if err := os.WriteFile(h.b.statusFile, ok, 0o644); err != nil {
		t.Fatal(err)
	}
	h.b.tick()
	if err := os.WriteFile(h.b.statusFile, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	h.b.tick()
	if n := strings.Count(h.logs.String(), "没能应用最新规则"); n != 2 {
		t.Fatalf("恢复后再失败应再记一次，实际 %d", n)
	}
}

func TestFirewallBridgeSurvivesPanics(t *testing.T) {
	h := newFWHarness(t)
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	h.b.served = func() []int { panic("boom") }
	h.b.tick() // 不能把 panic 抛出去
	if !strings.Contains(h.logs.String(), "桥接 panic") {
		t.Fatalf("应记一条：%s", h.logs.String())
	}
	h.b.served = func() []int { return []int{443} }
	h.b.tick()
	if !h.exists() {
		t.Fatal("下一轮应恢复")
	}
}

// syn_scan 信号进来源守卫后：一次就到 L2（只限未认证连接），并带进上报窗口。
func TestSynScanSignalReachesGuardAndReport(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("p", clk.now())
	emitSynScan(netip.MustParseAddr("198.51.100.77"))
	e := entryOf(g, "198.51.100.77")
	if e == nil || e.score != scenarioWeights[ScenarioSynScan] || e.levelOf(clk.now()) < 2 {
		t.Fatalf("syn_scan 一次应到 L2：%+v", e)
	}
	w := g.drainWindow("p", clk.now())
	found := false
	for _, b := range w.Buckets {
		if b.Source == "198.51.100.77" && b.Scenario == uint8(ScenarioSynScan) && b.Count == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("窗口里应有一条 syn_scan：%+v", w.Buckets)
	}
	// IPv6 以 /64 为键
	emitSynScan(netip.MustParseAddr("2001:db8:1:2::"))
	if entryOf(g, "2001:db8:1:2:aaaa::1") == nil {
		t.Fatal("同一 /64 里的其他地址应共用一个条目")
	}
}

func TestFirewallBridgeRulesRoundTripThroughHelperParser(t *testing.T) {
	h := newFWHarness(t)
	h.setCfg(fwCfg(DefenseEnforce, DefenseEnforce))
	h.good = []netip.Addr{netip.MustParseAddr("198.51.100.9"), netip.MustParseAddr("2001:db8:1:2::")}
	for i := 0; i < 300; i++ {
		h.entries = append(h.entries, defrules.Entry{
			ID: uint64(i + 1), Level: 4, Prefix: netip.MustParsePrefix(fmt.Sprintf("203.%d.%d.0/24", i/250, i%250)), Deadline: h.now.Add(time.Hour),
		})
	}
	h.b.tick()
	r := h.rules()
	if _, err := r.Compile(h.now); err != nil {
		t.Fatalf("助手必须能编译：%v", err)
	}
}

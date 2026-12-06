package kernel

// 防御层的本地配置与总开关（docs/node-defense/DESIGN.md 第 1、2 节）。
//
// 总开关 mode 在本机配置文件里是上限（不变量 I5）：面板后台设的开关只能在它之下取值，
// 本机写 off 就永远是 off，面板越不过去（defense_panel.go）：
//   - off：防御层整体关闭，不计信号、不做任何处置，连接路径与没有防御层时一致；
//   - monitor：只计信号、只记「本来会怎么处置」，不动连接；
//   - enforce：各级按自己的状态执行。
//
// 各级 levels 的状态同样是 off / monitor / enforce，实际生效的状态取总开关与该级状态里较小的一个。
// 文件里的 levels 是面板还没给过设置时的基线；面板设过之后各级以面板为准（总开关仍受上面的上限）。
//
// 缺省是关：本机没写 mode（没有配置文件，或文件里没有这一项）、面板也没给过设置时，整层 off，
// 节点不拦、不降级、不拖延任何连接。这时本机不设上限，面板给了设置就按面板的来。
// 本机写了 mode 而面板没给设置时，各级用文件里的基线（没写的级别：L2 enforce，L3～L5 monitor）。
//
// 配置文件坏了不能让节点掉线（I2）：解析或校验失败就保留上一份有效配置，同一种错误只记一次日志。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// DefenseMode 是三态开关。数值越大越激进，生效状态取两者较小值。
type DefenseMode uint8

const (
	DefenseOff DefenseMode = iota
	DefenseMonitor
	DefenseEnforce
)

func (m DefenseMode) String() string {
	switch m {
	case DefenseOff:
		return "off"
	case DefenseMonitor:
		return "monitor"
	case DefenseEnforce:
		return "enforce"
	}
	return "invalid"
}

func parseDefenseMode(s string) (DefenseMode, error) {
	switch s {
	case "off":
		return DefenseOff, nil
	case "monitor":
		return DefenseMonitor, nil
	case "enforce":
		return DefenseEnforce, nil
	}
	return 0, fmt.Errorf("mode %q must be off, monitor or enforce", s)
}

// 处置级别。L0/L1 只观察，不会被配置成动作；L4/L5 由后续阶段（规则下发）使用，这里先占位校验。
const (
	LevelL2 = 2
	LevelL3 = 3
	LevelL4 = 4
	LevelL5 = 5
)

// DefenseConfig 是生效中的防御配置，只读快照，整体原子替换。
type DefenseConfig struct {
	// Master 是总开关。本机配置里它是给面板的上限；生效配置里它是合并后的结果（defense_panel.go）。
	Master DefenseMode
	// MasterUnset 为真表示本机没写 mode：面板给过设置之前整层 off，给了之后总开关以面板为准。
	// 为假时 Master 是本机写下的上限，面板只能往下收。只在本机配置里有意义。
	MasterUnset bool
	// Levels 下标是级别（0..5），L0/L1 恒为 monitor 语义（只计数），不看这里。
	Levels [6]DefenseMode

	// 表与队列的上限（I8）。
	MaxSources     int
	MaxTarpitTotal int
	MaxTarpitPer   int
	TarpitDelay    time.Duration

	// NeverBlock 是本机配置的「永不丢弃」网段（面板地址、监控探针、自家中转等）：规则命中也放行（I11）。
	NeverBlock []netip.Prefix

	// Infrastructure 是本机配置的「基础设施」网段：自家中转入口、探针这类会把大量客户端或探测折成一个来源的
	// 机器。来源落在里面时防御层不计分（也永不丢弃），上报按网段折成一桶并打 infrastructure 标
	// （defense_report.go），这样它们既不淹没数据，也不会因为背后的扫描把入口本身限掉。
	Infrastructure []netip.Prefix

	// ProxyProtocolFrom 是允许发 PROXY protocol（v1 / v2）头的可信前置网段（自家中转入口）。来自这些网段的
	// TCP 连接先读头，之后整条连接按头里的真实客户端地址算来源：防御、设备数、路由里的来源 IP 都看真实地址
	// （accept_proxyproto.go）。头缺失时按入口自己的地址照常服务（入口逐条规则开启 PROXY 时的过渡期），头非法关连接。
	// 这些网段同时视为 Infrastructure。
	ProxyProtocolFrom []netip.Prefix

	// ProxyProtocolHosts 是 proxy_protocol.from 里写的主机名（DDNS 前置），定时解析后并入可信前置（defense_pphosts.go）。
	ProxyProtocolHosts []string

	// KernelFW 打开后，节点把 L4/L5 的丢弃规则与端口扫描参数写给 root 助手（defense_fw_run.go），由内核 nft 表执行。
	// 只看本机文件（面板不能打开它）：它要求装过助手的 path 单元，缺省关。
	KernelFW bool
}

// DefaultDefenseConfig 是没有配置文件时的缺省：本机不设上限（Master enforce），但没写 mode（MasterUnset），
// 所以面板给过设置之前整层 off。各级的值是基线，本机写了 mode 而面板没给设置时才用到。
func DefaultDefenseConfig() DefenseConfig {
	var c DefenseConfig
	c.Master = DefenseEnforce
	c.MasterUnset = true
	c.Levels[LevelL2] = DefenseEnforce
	c.Levels[LevelL3] = DefenseMonitor
	c.Levels[LevelL4] = DefenseMonitor
	c.Levels[LevelL5] = DefenseMonitor
	c.MaxSources = sourceGuardMaxEntries
	c.MaxTarpitTotal = 2048
	c.MaxTarpitPer = 4
	c.TarpitDelay = 3 * time.Second
	return c
}

// effective 返回某一级实际生效的状态：总开关与该级状态取较小值。
func (c *DefenseConfig) effective(level int) DefenseMode {
	if level < 0 || level >= len(c.Levels) {
		return DefenseOff
	}
	if c.Master < c.Levels[level] {
		return c.Master
	}
	return c.Levels[level]
}

type defenseConfigFile struct {
	Mode   string            `json:"mode"`
	Levels map[string]string `json:"levels"`
	Limits struct {
		MaxSources     int `json:"max_sources"`
		MaxTarpitTotal int `json:"max_tarpit_total"`
		MaxTarpitPer   int `json:"max_tarpit_per_source"`
		TarpitDelayMS  int `json:"tarpit_delay_ms"`
	} `json:"limits"`
	NeverBlock     []string `json:"never_block"`
	Infrastructure []string `json:"infrastructure"`
	ProxyProtocol  struct {
		From []string `json:"from"`
	} `json:"proxy_protocol"`
	KernelFW struct {
		Enabled bool `json:"enabled"`
	} `json:"kernel_fw"`
}

// maxNeverBlock 是 never_block、infrastructure、proxy_protocol.from 各自的条数上限。
const maxNeverBlock = 256

var levelKeys = map[string]int{"L2": LevelL2, "L3": LevelL3, "L4": LevelL4, "L5": LevelL5}

// parsePrefixList 解析一组地址或网段（单个地址按整地址网段），条数超限或任一条不合法都报错。
func parsePrefixList(field string, raw []string) ([]netip.Prefix, error) {
	if len(raw) > maxNeverBlock {
		return nil, fmt.Errorf("defense config: %s 最多 %d 条", field, maxNeverBlock)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			if a, aerr := netip.ParseAddr(s); aerr == nil {
				p, err = netip.PrefixFrom(a, a.BitLen()), nil
			}
		}
		if err != nil {
			return nil, fmt.Errorf("defense config: %s %q 不是合法的地址或网段", field, s)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// parseTrustList 与 parsePrefixList 相同，另外接受主机名（不含通配符），主机名单独返回、由 defense_pphosts.go 定时解析。
func parseTrustList(field string, raw []string) ([]netip.Prefix, []string, error) {
	var addrs, hosts []string
	for _, s := range raw {
		if _, err := netip.ParsePrefix(s); err == nil {
			addrs = append(addrs, s)
		} else if _, err := netip.ParseAddr(s); err == nil {
			addrs = append(addrs, s)
		} else if validTrustHostname(s) {
			hosts = append(hosts, strings.ToLower(strings.TrimSuffix(s, ".")))
		} else {
			return nil, nil, fmt.Errorf("defense config: %s %q 不是合法的地址、网段或主机名（不支持通配符）", field, s)
		}
	}
	if len(raw) > maxNeverBlock {
		return nil, nil, fmt.Errorf("defense config: %s 最多 %d 条", field, maxNeverBlock)
	}
	prefixes, err := parsePrefixList(field, addrs)
	if err != nil {
		return nil, nil, err
	}
	return prefixes, hosts, nil
}

// prefixOf 返回 addr 落在的第一个网段。
func prefixOf(addr netip.Addr, prefixes []netip.Prefix) (netip.Prefix, bool) {
	a := addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(a) {
			return p, true
		}
	}
	return netip.Prefix{}, false
}

// infrastructurePrefix 判断来源是否落在基础设施网段（含 PROXY 可信前置）里，是则返回该网段。
func (c *DefenseConfig) infrastructurePrefix(addr netip.Addr) (netip.Prefix, bool) {
	if p, ok := prefixOf(addr, c.Infrastructure); ok {
		return p, true
	}
	return prefixOf(addr, proxyProtocolPrefixes(c))
}

// ParseDefenseConfig 解析并严格校验配置文件内容：未知字段、未知级别、越界数值一律拒绝。
func ParseDefenseConfig(data []byte) (DefenseConfig, error) {
	c := DefaultDefenseConfig()
	if len(bytes.TrimSpace(data)) == 0 {
		return c, nil
	}
	var f defenseConfigFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return DefenseConfig{}, fmt.Errorf("defense config: %w", err)
	}
	if f.Mode != "" {
		m, err := parseDefenseMode(f.Mode)
		if err != nil {
			return DefenseConfig{}, fmt.Errorf("defense config: %w", err)
		}
		c.Master, c.MasterUnset = m, false
	}
	for k, v := range f.Levels {
		lvl, ok := levelKeys[k]
		if !ok {
			return DefenseConfig{}, fmt.Errorf("defense config: unknown level %q (allowed: L2, L3, L4, L5)", k)
		}
		m, err := parseDefenseMode(v)
		if err != nil {
			return DefenseConfig{}, fmt.Errorf("defense config: level %s: %w", k, err)
		}
		c.Levels[lvl] = m
	}
	if v := f.Limits.MaxSources; v != 0 {
		if v < 1024 || v > 4<<20 {
			return DefenseConfig{}, fmt.Errorf("defense config: limits.max_sources %d out of range [1024, 4194304]", v)
		}
		c.MaxSources = v
	}
	if v := f.Limits.MaxTarpitTotal; v != 0 {
		if v < 1 || v > 65536 {
			return DefenseConfig{}, fmt.Errorf("defense config: limits.max_tarpit_total %d out of range [1, 65536]", v)
		}
		c.MaxTarpitTotal = v
	}
	if v := f.Limits.MaxTarpitPer; v != 0 {
		if v < 1 || v > 64 {
			return DefenseConfig{}, fmt.Errorf("defense config: limits.max_tarpit_per_source %d out of range [1, 64]", v)
		}
		c.MaxTarpitPer = v
	}
	if v := f.Limits.TarpitDelayMS; v != 0 {
		if v < 100 || v > 30000 {
			return DefenseConfig{}, fmt.Errorf("defense config: limits.tarpit_delay_ms %d out of range [100, 30000]", v)
		}
		c.TarpitDelay = time.Duration(v) * time.Millisecond
	}
	var err error
	if c.NeverBlock, err = parsePrefixList("never_block", f.NeverBlock); err != nil {
		return DefenseConfig{}, err
	}
	if c.Infrastructure, err = parsePrefixList("infrastructure", f.Infrastructure); err != nil {
		return DefenseConfig{}, err
	}
	if c.ProxyProtocolFrom, c.ProxyProtocolHosts, err = parseTrustList("proxy_protocol.from", f.ProxyProtocol.From); err != nil {
		return DefenseConfig{}, err
	}
	c.KernelFW = f.KernelFW.Enabled
	return c, nil
}

var activeDefenseConfig atomic.Pointer[DefenseConfig]

func init() {
	localDefense = DefaultDefenseConfig()
	recomputeDefenseLocked() // 包初始化时没有并发，不用拿 defenseMu
}

// CurrentDefenseConfig 返回当前生效配置的只读快照（本机配置与各面板设置合并后的结果，见 defense_panel.go）。
func CurrentDefenseConfig() *DefenseConfig { return activeDefenseConfig.Load() }

// SetDefenseConfig 原子替换本机配置并重算生效配置。
func SetDefenseConfig(c DefenseConfig) {
	defenseMu.Lock()
	defer defenseMu.Unlock()
	localDefense = c
	recomputeDefenseLocked()
}

// WatchDefenseConfig 读取并监视配置文件：启动时读一次，之后每 interval 比较修改时间与大小，变了才重读。
// 文件不存在等于没有配置（用缺省）。解析失败保留上一份有效配置，同一种错误只记一次。
// 日志里的总开关与级别是合并面板设置之后实际生效的值。
// 在 ctx 结束时返回；调用方应放在自己的 goroutine 里。
func WatchDefenseConfig(ctx context.Context, path string, interval time.Duration, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	var lastMod time.Time
	var lastSize int64 = -1
	lastErr := ""
	var resolveHosts func([]string)
	load := func() {
		st, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				if lastSize != -2 {
					lastSize, lastMod = -2, time.Time{}
					SetDefenseConfig(DefaultDefenseConfig())
					log.Info("防御配置文件不存在，使用缺省（面板下发设置之前防御层关闭）", "path", path)
				}
				return
			}
			if msg := err.Error(); msg != lastErr {
				lastErr = msg
				log.Warn("读不到防御配置，保留上一份有效配置", "path", path, "err", err)
			}
			return
		}
		if st.ModTime().Equal(lastMod) && st.Size() == lastSize {
			return
		}
		data, err := os.ReadFile(path)
		if err == nil {
			var c DefenseConfig
			if c, err = ParseDefenseConfig(data); err == nil {
				lastMod, lastSize, lastErr = st.ModTime(), st.Size(), ""
				SetDefenseConfig(c)
				resolveHosts(c.ProxyProtocolHosts)
				cur := CurrentDefenseConfig()
				log.Info("防御配置已加载", "总开关", cur.Master.String(), "L2", cur.effective(LevelL2).String(), "L3", cur.effective(LevelL3).String())
				return
			}
		}
		lastMod, lastSize = st.ModTime(), st.Size() // 同一份坏文件不反复解析
		if msg := err.Error(); msg != lastErr {
			lastErr = msg
			log.Warn("防御配置无效，保留上一份有效配置", "path", path, "err", err)
		}
	}
	lastHostFail := ""
	resolveHosts = func(hosts []string) {
		failed := resolveProxyProtocolHosts(ctx, hosts)
		if msg := strings.Join(failed, ","); msg != lastHostFail {
			lastHostFail = msg
			if msg != "" {
				log.Warn("可信前置主机名解析失败，沿用上次结果", "hosts", msg)
			}
		}
	}
	load()
	t := time.NewTicker(interval)
	defer t.Stop()
	h := time.NewTicker(hostResolveInterval)
	defer h.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			load()
		case <-h.C:
			if hosts := CurrentDefenseConfig().ProxyProtocolHosts; len(hosts) > 0 || len(resolvedProxyProtocolHosts()) > 0 {
				resolveHosts(hosts)
			}
		}
	}
}

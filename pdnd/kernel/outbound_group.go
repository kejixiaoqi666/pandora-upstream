package kernel

// 出站组：type=group 的出站自己不连网，按策略在成员（同一份分流里的普通出站或内建 direct）里选一个。
//
//   - fallback（缺省）：按成员顺序取第一个在线的；
//   - hash：按用户号对成员做最高随机权重（rendezvous）哈希，同一用户总落在同一成员，
//     成员下线只挪走落在它上面的用户，恢复后回原位。
//
// 健康只由主动检查定：经成员向检查地址发一条 HTTP GET，回 204 算成功；连续 groupDownAfter 次失败下线，
// 下线后连续 groupUpAfter 次成功恢复。真实拨号失败不直接计数：直连成员拨不通用户给的目标（域名不存在、端口没开）
// 和成员坏了分不开，直接计数等于让任何一个用户反复连一个关着的端口就能把整组的首选成员踢下线。
// 真实拨号失败只做两件事：这条连接立刻换下一个成员重试（还没发过数据，重试安全）；叫醒这个成员的检查循环马上查一次
// （每个成员同时至多一个待办，查过一次至少隔 groupKickGap 才会再被叫醒），失败后按 groupRetryGap 连查，
// 真坏了几秒内下线，用户的坏目标叫不下线。全部成员都下线时仍按顺序尝试，不因为检查误判把整组拒掉。
//
// 没有组的分流在拨号路径上只多一次 map 查找；选成员只读各成员的一个原子量，不加锁、不分配。

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/confnum"
	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

// GroupType 是出站组的出站类型。
const GroupType = "group"

const (
	maxGroupMembers      = 16
	groupDownAfter       = 3
	groupUpAfter         = 2
	defaultProbeURL      = "http://cp.cloudflare.com/generate_204"
	defaultProbeInterval = 30 * time.Second
	minProbeInterval     = 5 * time.Second
	maxProbeInterval     = 10 * time.Minute
	probeTimeout         = 5 * time.Second
	maxProbeURLLen       = 256
)

// 检查节奏，测试会调小。
var (
	// groupRetryGap 是在线成员检查失败后、到下线之前连查的间隔。
	groupRetryGap = time.Second
	// groupKickGap 是真实拨号失败叫醒检查的最小间隔：一个用户连坏目标最多让每个成员每秒多查一次。
	groupKickGap = time.Second
)

// groupSettingKeys 是出站组 settings 认的全部键；多余的键拒收（与面板 validateGroupSettings 同口径），免得写了以为生效。
var groupSettingKeys = map[string]bool{"members": true, "strategy": true, "probe_url": true, "probe_interval_s": true}

type groupStrategy uint8

const (
	strategyFallback groupStrategy = iota
	strategyHash
)

// memberHealth 是一个成员出站的健康；同一份分流里被几个组引用的成员共用一份、一个检查循环。
// down 由检查循环写、拨号路径读；fail / ok 只有检查循环自己读写。
type memberHealth struct {
	tag      string
	down     atomic.Bool
	fail, ok int
	target   probeTarget
	interval time.Duration
	// kick 叫醒检查循环马上查一次（容量 1，非阻塞发）。
	kick chan struct{}
}

// record 记一次检查结果，返回下次检查前等多久：在线成员失败了、还没到下线，按 groupRetryGap 连查。
func (h *memberHealth) record(success bool) time.Duration {
	if !h.down.Load() {
		if success {
			h.fail = 0
			return h.interval
		}
		h.fail++
		if h.fail >= groupDownAfter {
			h.down.Store(true)
			h.fail, h.ok = 0, 0
			return h.interval
		}
		return groupRetryGap
	}
	if !success {
		h.ok = 0
		return h.interval
	}
	h.ok++
	if h.ok >= groupUpAfter {
		h.down.Store(false)
		h.fail, h.ok = 0, 0
	}
	return h.interval
}

// wake 叫醒检查循环；已有待办就不再排。
func (h *memberHealth) wake() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

type outboundGroup struct {
	tag      string
	strategy groupStrategy
	members  []string
	health   []*memberHealth
}

type probeTarget struct {
	dest M.Socksaddr
	host string
	path string
}

// parseGroup 校验并构造一个出站组。isMember 报告标签是不是能当成员的普通出站（含内建 direct，不含 block 与组）；
// healthOf 按成员标签给共用的健康状态。成员第一次被引用时定检查地址，间隔取引用它的组里最短的。
func parseGroup(item core.Outbound, isMember func(string) bool, healthOf func(string) *memberHealth) (*outboundGroup, error) {
	for k := range item.Settings {
		if !groupSettingKeys[k] {
			return nil, fmt.Errorf("出站组 %q 的 settings 不认 %q（只认 members、strategy、probe_url、probe_interval_s）", item.Tag, k)
		}
	}
	g := &outboundGroup{tag: item.Tag}
	strategy, _ := item.Settings["strategy"].(string)
	switch s := strings.ToLower(strings.TrimSpace(strategy)); s {
	case "", "fallback":
		g.strategy = strategyFallback
	case "hash":
		g.strategy = strategyHash
	default:
		return nil, fmt.Errorf("出站组 %q 的 strategy %q 不支持（fallback / hash）", item.Tag, s)
	}
	probeURL, _ := item.Settings["probe_url"].(string)
	probeURL = strings.TrimSpace(probeURL)
	if probeURL == "" {
		probeURL = defaultProbeURL
	}
	target, err := parseProbeURL(probeURL)
	if err != nil {
		return nil, fmt.Errorf("出站组 %q 的 probe_url: %w", item.Tag, err)
	}
	interval := defaultProbeInterval
	if v, present := item.Settings["probe_interval_s"]; present {
		n, ok := confnum.Int(v)
		d := time.Duration(n) * time.Second
		if !ok || d < minProbeInterval || d > maxProbeInterval {
			return nil, fmt.Errorf("出站组 %q 的 probe_interval_s 须是 %d–%d 的整数", item.Tag, int(minProbeInterval/time.Second), int(maxProbeInterval/time.Second))
		}
		interval = d
	}
	raw, ok := item.Settings["members"].([]any)
	if !ok || len(raw) == 0 || len(raw) > maxGroupMembers {
		return nil, fmt.Errorf("出站组 %q 要有 1 到 %d 个成员", item.Tag, maxGroupMembers)
	}
	seen := make(map[string]bool, len(raw))
	for _, v := range raw {
		tag, _ := v.(string)
		if tag == "" || seen[tag] {
			return nil, fmt.Errorf("出站组 %q 的成员为空或重复", item.Tag)
		}
		if !isMember(tag) {
			return nil, fmt.Errorf("出站组 %q 的成员 %q 不是可用的普通出站（不存在、是 block 或也是出站组）", item.Tag, tag)
		}
		seen[tag] = true
		h := healthOf(tag)
		if h.interval == 0 {
			h.target, h.interval = target, interval
		} else if interval < h.interval {
			h.interval = interval
		}
		g.members = append(g.members, tag)
		g.health = append(g.health, h)
	}
	return g, nil
}

// parseProbeURL 只收 http://主机[:端口]/路径：检查走成员出站发一条明文请求，节点上不做 TLS 校验。
// 主机是 IP 字面量时只收公网地址（core.IsPublicAddr），主机名不能是 localhost、*.localhost（RFC 6761 固定指向本机）：
// 代理成员把检查地址原样交给代理解析，这两样到代理那里就是代理自己。与面板 groupProbeURLOK 同口径。
func parseProbeURL(raw string) (probeTarget, error) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxProbeURLLen || u.Scheme != "http" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return probeTarget{}, errors.New("须是 http://主机[:端口]/路径")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !core.IsPublicAddr(ip.Unmap()) {
		return probeTarget{}, errors.New("主机是 IP 时只能是公网地址")
	}
	if host := strings.TrimSuffix(strings.ToLower(u.Hostname()), "."); host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return probeTarget{}, errors.New("主机不能是 localhost")
	}
	port := uint16(80)
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return probeTarget{}, errors.New("端口不合法")
		}
		port = uint16(n)
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return probeTarget{dest: M.ParseSocksaddrHostPort(u.Hostname(), port), host: u.Host, path: path}, nil
}

// order 把这次连接要试的成员下标按顺序写进 buf：先在线的（按策略排），再下线的（按原顺序兜底）。不分配。
func (g *outboundGroup) order(userID int64, buf []int) []int {
	n := len(g.members)
	if g.strategy == strategyHash {
		// 在线成员按 rendezvous 分数从高到低（成员 ≤16，插入排序）
		var scores [maxGroupMembers]uint64
		for i := 0; i < n; i++ {
			if g.health[i].down.Load() {
				continue
			}
			s := rendezvous(userID, g.members[i])
			scores[i] = s
			j := len(buf)
			buf = append(buf, i)
			for j > 0 && scores[buf[j-1]] < s {
				buf[j] = buf[j-1]
				j--
			}
			buf[j] = i
		}
	} else {
		for i := 0; i < n; i++ {
			if !g.health[i].down.Load() {
				buf = append(buf, i)
			}
		}
	}
	for i := 0; i < n; i++ {
		if g.health[i].down.Load() {
			buf = append(buf, i)
		}
	}
	return buf
}

// rendezvous 是（用户号, 成员标签）的 64 位 FNV-1a 再经 splitmix64 收尾：成员集合变了，只有落在变化成员上的用户会动。
func rendezvous(userID int64, tag string) uint64 {
	const prime = 1099511628211
	h := uint64(14695981039346656037)
	u := uint64(userID)
	for i := 0; i < 8; i++ {
		h ^= u & 0xff
		h *= prime
		u >>= 8
	}
	for i := 0; i < len(tag); i++ {
		h ^= uint64(tag[i])
		h *= prime
	}
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	h ^= h >> 31
	return h
}

// groupDial 在组成员上按顺序试 try，直到成功或都失败。失败了叫醒那个成员的检查，不直接计数（见文件头）。
// 被分流或私网保护拒绝、调用方取消属于这条连接本身，不换成员。
func groupDial[T any](ctx context.Context, g *outboundGroup, userID int64, try func(tag string) (T, error)) (T, error) {
	var buf [maxGroupMembers]int
	var zero T
	var lastErr error
	for _, i := range g.order(userID, buf[:0]) {
		c, err := try(g.members[i])
		if err == nil {
			return c, nil
		}
		lastErr = err
		switch {
		case ctx.Err() != nil, errors.Is(err, outbound.ErrPrivateDestination), errors.Is(err, outbound.ErrBlocked):
			return zero, err
		case errors.Is(err, outbound.ErrUDPNotSupported):
			// 成员本来就不承载 UDP，不是故障
		default:
			g.health[i].wake()
		}
	}
	return zero, lastErr
}

// startProbes 给被组引用的每个成员起一个检查循环；Close 时停。
func (r *Runtime) startProbes(health []*memberHealth) {
	if len(health) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stopProbes = cancel
	for _, h := range health {
		r.probeWG.Add(1)
		go func() {
			defer r.probeWG.Done()
			r.probeLoop(ctx, h)
		}()
	}
}

func (r *Runtime) probeLoop(ctx context.Context, h *memberHealth) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	var lastKick time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-h.kick:
			if time.Since(lastKick) < groupKickGap {
				continue
			}
			lastKick = time.Now()
			timer.Stop()
		}
		ok := r.probeOnce(ctx, h.tag, h.target)
		if ctx.Err() != nil {
			return // 停的时候的结果不算数
		}
		timer.Reset(h.record(ok))
	}
}

// probeOnce 经成员出站发一条 GET，只有回 204 才算成功（别的 2xx 多半是被劫持的跳转页，不算）。
// 检查地址来自面板、由节点自己发起：direct 成员（含内建 direct）按 core.DialPublic 的口径拨（DialTCPPublic：只连公网、
// 不连本机，不看 allow_private_destinations，源 IP 照旧）；代理成员把检查地址原样交给代理，探的是代理那一侧的网络，
// 这在设计之内，明摆着指向本机的主机名（localhost）与非公网 IP 字面量在 parseProbeURL 就拒了。
func (r *Runtime) probeOnce(parent context.Context, member string, target probeTarget) bool {
	ctx, cancel := context.WithTimeout(parent, probeTimeout)
	defer cancel()
	o, release, ok := r.outbound.Acquire(member)
	if !ok {
		return false
	}
	defer release()
	var conn net.Conn
	var err error
	if d, isDirect := o.(*outbound.Direct); isDirect {
		conn, err = d.DialTCPPublic(ctx, target.dest)
	} else {
		conn, err = o.DialTCP(ctx, target.dest)
	}
	if err != nil {
		return false
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: pandora-native-probe\r\nConnection: close\r\n\r\n", target.path, target.host); err != nil {
		return false
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}

// groupHealth 列出这一代分流里全部出站组成员的状态，按组、成员在配置里的顺序。
func (r *Runtime) groupHealth() []core.GroupMemberHealth {
	var out []core.GroupMemberHealth
	for _, g := range r.groupList {
		for i, m := range g.members {
			out = append(out, core.GroupMemberHealth{Group: g.tag, Member: m, Up: !g.health[i].down.Load()})
		}
	}
	return out
}

// GroupHealth 报 tag 入站当前生效分流里出站组成员的健康；入站不在、已退场或没用组时返回 nil。
func (c *NativeCore) GroupHealth(tag string) []core.GroupMemberHealth {
	c.mu.RLock()
	in := c.inbounds[tag]
	c.mu.RUnlock()
	if in == nil {
		return nil
	}
	in.mu.RLock()
	retired, plane := in.retired, in.plane
	in.mu.RUnlock()
	if retired || plane == nil {
		return nil
	}
	plane.mu.RLock()
	rt := plane.current
	plane.mu.RUnlock()
	if rt == nil {
		return nil
	}
	return rt.groupHealth()
}

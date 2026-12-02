package kernel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

// 出站组（升级计划批 3a/3b）：type=group 的出站不自己连网，按策略在成员（已有的普通出站）里选一个。
//
//   - fallback：按成员顺序取第一个健康的；
//   - hash：按用户号对成员做最高随机权重（rendezvous）哈希，同一用户总落在同一成员，
//     成员坏了只把落在它上面的用户挪走，恢复后回原位。
//
// 健康：主动检查（经成员请求一个返回 204 的地址）与被动检查（真实拨号失败）共用一个计数：
// 连续 groupDownAfter 次失败下线，下线后连续 groupUpAfter 次成功恢复。全部成员都下线时仍按顺序尝试，
// 不因为健康表误判把整组拒掉。拨号失败会立刻换下一个成员重试（这时还没发过数据，重试安全）。
const (
	GroupType = "group"

	maxGroupMembers      = 16
	groupDownAfter       = 3
	groupUpAfter         = 2
	defaultProbeURL      = "http://cp.cloudflare.com/generate_204"
	defaultProbeInterval = 30 * time.Second
	minProbeInterval     = 5 * time.Second
	maxProbeInterval     = 10 * time.Minute
	probeTimeout         = 5 * time.Second
)

type groupStrategy uint8

const (
	strategyFallback groupStrategy = iota
	strategyHash
)

// memberHealth 是一个成员出站的健康状态；同一成员被多个组引用时共用一份。
type memberHealth struct {
	mu   sync.Mutex
	down atomic.Bool
	fail int // 在线时的连续失败
	ok   int // 下线后的连续成功
}

// report 记一次检查结果（主动或被动），返回状态是否翻转。
func (h *memberHealth) report(success bool) bool {
	// 热路径：在线且没有积累失败时，成功不需要拿锁
	if success && !h.down.Load() {
		h.mu.Lock()
		h.fail = 0
		h.mu.Unlock()
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.down.Load() {
		if success {
			h.fail = 0
			return false
		}
		h.fail++
		if h.fail >= groupDownAfter {
			h.down.Store(true)
			h.fail, h.ok = 0, 0
			return true
		}
		return false
	}
	if !success {
		h.ok = 0
		return false
	}
	h.ok++
	if h.ok >= groupUpAfter {
		h.down.Store(false)
		h.fail, h.ok = 0, 0
		return true
	}
	return false
}

type outboundGroup struct {
	tag      string
	strategy groupStrategy
	members  []string
	health   []*memberHealth
	probe    probeTarget
	interval time.Duration
}

type probeTarget struct {
	dest M.Socksaddr
	host string
	path string
}

// parseGroup 校验并构造一个出站组。isMember 报告标签是不是可以当成员的普通出站（含内建 direct）。
func parseGroup(item core.Outbound, isMember func(string) bool, health func(string) *memberHealth) (*outboundGroup, error) {
	g := &outboundGroup{tag: item.Tag, interval: defaultProbeInterval}
	switch s := strings.ToLower(strings.TrimSpace(settingString(item.Settings, "strategy"))); s {
	case "", "fallback":
		g.strategy = strategyFallback
	case "hash":
		g.strategy = strategyHash
	default:
		return nil, fmt.Errorf("出站组 %q 的 strategy %q 不支持（fallback / hash）", item.Tag, s)
	}
	raw, ok := item.Settings["members"].([]any)
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("出站组 %q 缺少 members", item.Tag)
	}
	if len(raw) > maxGroupMembers {
		return nil, fmt.Errorf("出站组 %q 成员超过 %d 个", item.Tag, maxGroupMembers)
	}
	seen := make(map[string]bool, len(raw))
	for _, v := range raw {
		tag, _ := v.(string)
		tag = strings.TrimSpace(tag)
		if tag == "" || seen[tag] {
			return nil, fmt.Errorf("出站组 %q 的成员为空或重复", item.Tag)
		}
		if tag == BlockTag || !isMember(tag) {
			return nil, fmt.Errorf("出站组 %q 的成员 %q 不是可用的普通出站", item.Tag, tag)
		}
		seen[tag] = true
		g.members = append(g.members, tag)
		g.health = append(g.health, health(tag))
	}
	probeURL := strings.TrimSpace(settingString(item.Settings, "probe_url"))
	if probeURL == "" {
		probeURL = defaultProbeURL
	}
	target, err := parseProbeURL(probeURL)
	if err != nil {
		return nil, fmt.Errorf("出站组 %q 的 probe_url: %w", item.Tag, err)
	}
	g.probe = target
	if v, ok := item.Settings["probe_interval_s"]; ok {
		n, ok := v.(float64)
		d := time.Duration(n) * time.Second
		if !ok || n != float64(int64(n)) || d < minProbeInterval || d > maxProbeInterval {
			return nil, fmt.Errorf("出站组 %q 的 probe_interval_s 须是 %d–%d 的整数", item.Tag, int(minProbeInterval/time.Second), int(maxProbeInterval/time.Second))
		}
		g.interval = d
	}
	return g, nil
}

func settingString(settings map[string]any, key string) string {
	s, _ := settings[key].(string)
	return s
}

// parseProbeURL 只收 http://host[:port]/path：检查走成员出站的一条明文请求，不在节点上做 TLS 校验。
func parseProbeURL(raw string) (probeTarget, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.User != nil {
		return probeTarget{}, errors.New("须是 http://主机[:端口]/路径")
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

// order 把这次连接要尝试的成员下标按顺序写进 buf：先健康的（按策略排），再下线的（按原顺序兜底）。不分配内存。
func (g *outboundGroup) order(userID int64, buf []int) []int {
	n := len(g.members)
	if g.strategy == strategyHash {
		// 健康成员按 rendezvous 分数从高到低（成员 ≤16，插入排序）
		var scores [maxGroupMembers]uint64
		for i := 0; i < n; i++ {
			if g.health[i].down.Load() {
				continue
			}
			s := rendezvous(userID, g.members[i])
			j := len(buf)
			buf = append(buf, i)
			for j > 0 && scores[buf[j-1]] < s {
				buf[j] = buf[j-1]
				j--
			}
			buf[j] = i
			scores[i] = s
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

// rendezvous 是（用户号, 成员标签）的 64 位 FNV-1a 再做一次混合；成员集合变化时只有落在变化成员上的用户会动。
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
	// splitmix64 收尾，避免 FNV 低位分布不均
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	h ^= h >> 31
	return h
}

// groupDial 在组成员上依次尝试 try，直到成功或都失败；每次结果计入成员健康。
func groupDial[T any](ctx context.Context, g *outboundGroup, userID int64, try func(tag string) (T, error)) (T, error) {
	var buf [maxGroupMembers]int
	var zero T
	var lastErr error
	for _, i := range g.order(userID, buf[:0]) {
		c, err := try(g.members[i])
		if err == nil {
			g.health[i].report(true)
			return c, nil
		}
		lastErr = err
		if errors.Is(err, outbound.ErrUDPNotSupported) {
			// 成员本来就不承载 UDP，不是故障
			continue
		}
		if ctx.Err() != nil {
			// 调用方取消或超时，不是成员的问题，不计失败
			return zero, err
		}
		g.health[i].report(false)
	}
	return zero, lastErr
}

// startProbes 为被组引用的每个成员起一个主动检查循环；Close 时停止。
func (r *Runtime) startProbes() {
	type plan struct {
		target   probeTarget
		interval time.Duration
		health   *memberHealth
	}
	plans := map[string]*plan{}
	for _, tag := range r.groupOrder {
		g := r.groups[tag]
		for i, m := range g.members {
			p, ok := plans[m]
			if !ok {
				plans[m] = &plan{target: g.probe, interval: g.interval, health: g.health[i]}
				continue
			}
			if g.interval < p.interval {
				p.interval = g.interval
			}
		}
	}
	if len(plans) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stopProbes = cancel
	for member, p := range plans {
		r.probeWG.Add(1)
		go func(member string, p *plan) {
			defer r.probeWG.Done()
			t := time.NewTicker(p.interval)
			defer t.Stop()
			for {
				ok := r.probeOnce(ctx, member, p.target)
				if ctx.Err() != nil {
					return // 停止时的结果不算数
				}
				p.health.report(ok)
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}(member, p)
	}
}

// probeOnce 经成员出站发一条 GET，收到 204 才算健康。
func (r *Runtime) probeOnce(parent context.Context, member string, target probeTarget) bool {
	ctx, cancel := context.WithTimeout(parent, probeTimeout)
	defer cancel()
	conn, err := r.outbound.DialTCP(ctx, member, target.dest)
	if err != nil {
		return false
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: pdnd-probe\r\nConnection: close\r\n\r\n", target.path, target.host); err != nil {
		return false
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}

// groupHealth 列出运行时里全部出站组成员的状态，按组、成员在配置里的顺序。
func (r *Runtime) groupHealth() []core.GroupMemberHealth {
	var out []core.GroupMemberHealth
	for _, tag := range r.groupOrder {
		g := r.groups[tag]
		for i, m := range g.members {
			out = append(out, core.GroupMemberHealth{Group: g.tag, Member: m, Up: !g.health[i].down.Load()})
		}
	}
	return out
}

// GroupHealth 报 tag 入站当前生效路由里出站组成员的健康（core.GroupHealthSource，批 3b）；没有组或入站不在时返回 nil。
func (c *NativeCore) GroupHealth(tag string) []core.GroupMemberHealth {
	c.mu.RLock()
	in := c.inbounds[tag]
	c.mu.RUnlock()
	if in == nil {
		return nil
	}
	in.mu.RLock()
	plane := in.plane
	in.mu.RUnlock()
	if plane == nil {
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

var _ core.GroupHealthSource = (*NativeCore)(nil)

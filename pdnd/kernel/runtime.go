// Package kernel is Pandora's protocol-independent data-plane runtime.
//
// It owns one route engine and one outbound generation per inbound. Sing-box,
// Xray, and standalone compatibility processes are deliberately not imported
// here: protocol adapters are registered into this package and reach the
// network only through its DataPlane. The one core/ package it links is
// core/mieru, whose wire decoder runs behind a NativeCore adapter.
package kernel

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

const (
	DirectTag = "direct"
	BlockTag  = "block"
)

// Runtime is an immutable routing generation after Build succeeds. The
// outbound Set owns connection leases and performs safe replacement; Runtime
// only chooses a target and delegates the actual transport operation.
type Runtime struct {
	engine   *route.Engine
	outbound *outbound.Set
	once     sync.Once

	// 出站组（outbound_group.go）：groups 按标签查，groupList 按配置顺序给健康上报。没有组时都为空，
	// 拨号路径只多一次 map 查找。stopProbes 停掉成员的检查循环。
	groups     map[string]*outboundGroup
	groupList  []*outboundGroup
	stopProbes context.CancelFunc
	probeWG    sync.WaitGroup
}

// Build compiles one inbound's routing configuration with fail-closed rules.
// An absent configuration means direct-only operation. Unknown outbound types,
// unknown rule targets, malformed matchers, missing rule sets, and bad outbound groups are errors.
func Build(cfg *core.Routing) (*Runtime, error) {
	set := outbound.NewSet()
	closeOnError := true
	defer func() {
		if closeOnError {
			_ = set.Close()
		}
	}()

	direct, err := outbound.New(outbound.Options{Tag: DirectTag, Type: "direct"})
	if err != nil {
		return nil, fmt.Errorf("创建 direct 出站: %w", err)
	}
	block, err := outbound.New(outbound.Options{Tag: BlockTag, Type: "block"})
	if err != nil {
		return nil, fmt.Errorf("创建 block 出站: %w", err)
	}
	objects := map[string]outbound.Outbound{DirectTag: direct, BlockTag: block}
	dialer, ok := direct.(outbound.Dialer)
	if !ok {
		return nil, fmt.Errorf("direct 出站未实现上游拨号器")
	}

	var rules []route.RawRule
	var ruleSets map[string]*route.RuleSet
	var groupItems []core.Outbound
	final := DirectTag
	if cfg != nil {
		if strings.TrimSpace(cfg.Final) != "" {
			final = strings.TrimSpace(cfg.Final)
		}
		for _, item := range cfg.Outbounds {
			if item.Tag == "" || item.Type == "" {
				return nil, fmt.Errorf("出站必须同时提供 tag 和 type")
			}
			if _, exists := objects[item.Tag]; exists {
				return nil, fmt.Errorf("出站标签 %q 重复或覆盖内建出站", item.Tag)
			}
			if strings.EqualFold(strings.TrimSpace(item.Type), GroupType) {
				// 组的成员要等全部普通出站建好才能核对
				groupItems = append(groupItems, item)
				continue
			}
			upstream, settings, err := upstreamDialer(item, dialer)
			if err != nil {
				return nil, fmt.Errorf("创建出站 %q: %w", item.Tag, err)
			}
			o, err := outbound.New(outbound.Options{
				Tag:      item.Tag,
				Type:     item.Type,
				Settings: settings,
				Dialer:   upstream,
			})
			if err != nil {
				return nil, fmt.Errorf("创建出站 %q: %w", item.Tag, err)
			}
			objects[item.Tag] = o
		}
		ruleSets = cfg.RuleSets
		for _, item := range cfg.Routes {
			rules = append(rules, route.RawRule{
				Matcher:     item.Matcher,
				OutboundTag: item.OutboundTag,
				Audit:       item.Audit,
			})
		}
	}

	groups, groupList, health, err := buildGroups(groupItems, objects)
	if err != nil {
		return nil, err
	}
	if err := set.Replace(objects); len(err) > 0 {
		return nil, fmt.Errorf("安装出站 generation: %v", err)
	}
	tags := set.Tags()
	for tag := range groups {
		tags[tag] = true
	}
	engine, err := route.CompileStrict(rules, tags, final, ruleSets)
	if err != nil {
		_ = set.Close()
		return nil, fmt.Errorf("严格编译路由: %w", err)
	}
	closeOnError = false
	rt := &Runtime{engine: engine, outbound: set, groups: groups, groupList: groupList}
	rt.startProbes(health)
	return rt, nil
}

// upstreamDialer 给出站挑连上游用的拨号器：settings 带非空的 send_through 时另建一个绑了这个 IP 的直连，
// 并把这个键从交给出站构造的 settings 里去掉（严格解析键的出站不认它）。direct 自己读这个键，原样交下去。
func upstreamDialer(item core.Outbound, shared outbound.Dialer) (outbound.Dialer, map[string]any, error) {
	if _, present := item.Settings[outbound.SendThroughKey]; !present || strings.EqualFold(strings.TrimSpace(item.Type), DirectTag) {
		return shared, item.Settings, nil
	}
	source, err := outbound.SendThrough(item.Settings)
	if err != nil {
		return nil, nil, err
	}
	settings := make(map[string]any, len(item.Settings))
	for k, v := range item.Settings {
		if k != outbound.SendThroughKey {
			settings[k] = v
		}
	}
	if !source.IsValid() {
		return shared, settings, nil
	}
	bound, err := outbound.New(outbound.Options{Tag: item.Tag + "/upstream", Type: DirectTag,
		Settings: map[string]any{outbound.SendThroughKey: source.String()}})
	if err != nil {
		return nil, nil, err
	}
	return bound.(outbound.Dialer), settings, nil
}

// buildGroups 解析全部 type=group 的出站：成员只能是普通出站（含内建 direct），不能是 block、组（组不嵌套）。
// 返回按标签的组、按配置顺序的组，以及每个被引用成员的健康（一个成员一份、一个检查循环）。
func buildGroups(items []core.Outbound, objects map[string]outbound.Outbound) (map[string]*outboundGroup, []*outboundGroup, []*memberHealth, error) {
	if len(items) == 0 {
		return nil, nil, nil, nil
	}
	groups := make(map[string]*outboundGroup, len(items))
	list := make([]*outboundGroup, 0, len(items))
	var health []*memberHealth
	byTag := map[string]*memberHealth{}
	healthOf := func(tag string) *memberHealth {
		h, ok := byTag[tag]
		if !ok {
			h = &memberHealth{tag: tag, kick: make(chan struct{}, 1)}
			byTag[tag] = h
			health = append(health, h)
		}
		return h
	}
	isMember := func(tag string) bool { _, ok := objects[tag]; return ok && tag != BlockTag }
	for _, item := range items {
		// 组排在同名普通出站之前时，建普通出站那一轮看不到组（组留到这里才建），在这里补查；与面板同样整份拒绝
		_, dupGroup := groups[item.Tag]
		if _, dupOutbound := objects[item.Tag]; dupGroup || dupOutbound {
			return nil, nil, nil, fmt.Errorf("出站标签 %q 重复", item.Tag)
		}
		g, err := parseGroup(item, isMember, healthOf)
		if err != nil {
			return nil, nil, nil, err
		}
		groups[item.Tag] = g
		list = append(list, g)
	}
	return groups, list, health, nil
}

// Select 只报告会选哪个出站（诊断、SS UDP 按目标复查路由用）。数据面建上游走 routedDataPlane 的
// DialTCP / ListenUDP：经 route 一次匹配同时给出出站、审计编号与解析，再经 dialTag / listenTag 拨号。
func (r *Runtime) Select(meta route.Meta) string {
	return r.engine.Match(meta)
}

// route 按 meta 选出站，同一次匹配交回首条命中规则的审计编号（route.Engine.MatchAudit / Route），分流为域名目标
// 解析过时把结果一并交回（outbound.Routed），调用方放进拨号的 ctx：直连只连分流判过的地址，不再查第二次 DNS。
// 用不到按需解析时（目标是 IP、没有域名、表里没有 IP 类条件）直接 MatchAudit，与改前同一条路：不装解析闭包（它
// 捕获 ctx，要逃逸到堆上），也不构造 Resolution、不多拷 Meta（守卫 TestSelectRouteNoAllocWithoutIPRules，同机
// 对比见 PR #126）。拨号与建上游每条连接走一次，用它；UDP 逐包复查的 SelectRoute 只要出站，手工展开了同一个判断
// （多一层不能内联的调用就多拷一次一百多字节的 Meta，同机实测每次约 9 ns）。
func (r *Runtime) route(ctx context.Context, meta route.Meta) (string, int64, *outbound.Routed) {
	if r.plainMatch(&meta) {
		tag, audit := r.engine.MatchAudit(meta)
		return tag, audit, nil
	}
	return r.routeResolving(ctx, meta)
}

// plainMatch 报告 meta 用不到按需解析：目标是 IP、没有域名，或表里没有 IP 类条件。
func (r *Runtime) plainMatch(meta *route.Meta) bool {
	return meta.IP.IsValid() || meta.Domain == "" || !r.engine.ResolvesDomains()
}

// routeResolving 是 route 用得到按需解析的那一段：目标只有域名、表里有 IP 类条件。
func (r *Runtime) routeResolving(ctx context.Context, m route.Meta) (string, int64, *outbound.Routed) {
	if m.ResolveIP == nil { // 调用方已经装了（SS 的 UDP 读循环只查缓存）就不换
		m.ResolveIP = ruleResolveFunc(ctx, m.Domain)
	}
	tag, audit, res := r.engine.Route(m)
	if !res.Done {
		return tag, audit, nil
	}
	return tag, audit, outbound.NewRouted(m.Domain, res.All, res.Use)
}

// NeedsSniff 报告这条连接要不要先嗅探再选出站（route.Engine.NeedsSniff）。
func (r *Runtime) NeedsSniff(meta route.Meta) bool {
	return r.engine.NeedsSniff(meta)
}

// dialTag 经选好的出站 tag 拨上游：tag 是出站组时按组成员依次试（uid 定 hash 策略的成员），否则直接经出站集合拨，
// 出站租约跟着返回的 socket 走。选 tag 由调用方做（routedDataPlane 经 route 一次匹配同时拿到审计编号与解析）。
func (r *Runtime) dialTag(ctx context.Context, tag string, uid int64, destination M.Socksaddr) (net.Conn, error) {
	if g := r.groups[tag]; g != nil {
		return groupDial(ctx, g, uid, func(member string) (net.Conn, error) {
			return r.outbound.DialTCP(ctx, member, destination)
		})
	}
	return r.outbound.DialTCP(ctx, tag, destination)
}

func (r *Runtime) listenTag(ctx context.Context, tag string, uid int64, destination M.Socksaddr) (net.PacketConn, error) {
	if g := r.groups[tag]; g != nil {
		return groupDial(ctx, g, uid, func(member string) (net.PacketConn, error) {
			return r.outbound.ListenUDP(ctx, member, destination)
		})
	}
	return r.outbound.ListenUDP(ctx, tag, destination)
}

// ruleLookup 是分流按需解析用的解析器：阻塞解析（LookupNetIP）与只查缓存（Peek，SS 的 UDP 读循环用）。
// 生产用 *outbound.CachedResolver；做成接口只为测试数每个名字被问了几次（缓存之上的调用次数）。
type ruleLookup interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	Peek(network, host string, owner int64) ([]netip.Addr, bool)
}

// ruleResolver 是 IP 类规则按需解析域名目标用的解析器：全进程共用的那一份。解析结果经 ctx 带进拨号与发包
// （Runtime.route），直连不再自己解析这个名字。做成变量只为测试换成计数的。
var ruleResolver ruleLookup = outbound.SystemResolver()

// ruleResolveFunc 是 IP 类规则对域名目标的按需解析（route.Meta.ResolveIP）：阻塞解析，在会话自己的 goroutine 里用；
// 等多久受 ctx 与解析器自己的上限（outbound 的 dnsLookupTimeout，5 秒）约束，解析失败返回空，这些规则不命中。
// ctx 里已经有这个名字的分流结果（UDP 会话先按首包复查、再建上游）就用那次的，不再解析，判出同一个出站。
func ruleResolveFunc(ctx context.Context, domain string) func(string) []netip.Addr {
	if routed := outbound.RoutedFrom(ctx, domain); routed != nil {
		return func(string) []netip.Addr { return routed.All }
	}
	return func(host string) []netip.Addr {
		addrs, _ := ruleResolver.LookupNetIP(ctx, "ip", host)
		return addrs
	}
}

// Close 先停成员的检查循环（检查经出站集合拨号，要在集合关之前停），再关出站集合。
func (r *Runtime) Close() error {
	var err error
	r.once.Do(func() {
		if r.stopProbes != nil {
			r.stopProbes()
			r.probeWG.Wait()
		}
		err = r.outbound.Close()
	})
	return err
}

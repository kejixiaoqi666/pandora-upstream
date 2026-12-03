package kernel

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// groupTestProxy 是一个只认 CONNECT 的 HTTP 代理，当出站组的成员（http 出站）用：
// 连 probeHost 回一条 204，连 deadHost 回 502（目标不通，代理自己是好的），连别的目标回 200 后写自己的名字再关。
// stop 关掉监听（成员坏了：拨号立刻被拒），start 在同一个端口重新监听。
type groupTestProxy struct {
	name    string
	addr    string
	mu      sync.Mutex
	ln      net.Listener
	tunnels atomic.Int64 // 建成的用户隧道（不含检查）
	probes  atomic.Int64
	sources sync.Map // 对端 IP → struct{}
}

const (
	probeHost = "probe.test"
	deadHost  = "dead.test"
)

func newGroupTestProxy(t *testing.T, name string) *groupTestProxy {
	t.Helper()
	p := &groupTestProxy{name: name, addr: "127.0.0.1:0"}
	p.start(t)
	p.addr = p.ln.Addr().String()
	t.Cleanup(p.stop)
	return p
}

func (p *groupTestProxy) start(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.ln = ln
	p.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
}

func (p *groupTestProxy) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		_ = p.ln.Close()
		p.ln = nil
	}
}

func (p *groupTestProxy) serve(c net.Conn) {
	defer c.Close()
	if host, _, err := net.SplitHostPort(c.RemoteAddr().String()); err == nil {
		p.sources.Store(host, struct{}{})
	}
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil || req.Method != http.MethodConnect {
		return
	}
	host, _, _ := net.SplitHostPort(req.Host)
	switch host {
	case deadHost:
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
	case probeHost:
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		if _, err := http.ReadRequest(br); err != nil {
			return
		}
		p.probes.Add(1)
		_, _ = io.WriteString(c, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
	default:
		p.tunnels.Add(1)
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"+p.name)
	}
}

func (p *groupTestProxy) outbound() core.Outbound {
	host, port, _ := net.SplitHostPort(p.addr)
	return core.Outbound{Tag: p.name, Type: "http", Settings: map[string]any{"server": host, "server_port": port}}
}

// fastGroupProbes 把检查节奏调到测试量级。
func fastGroupProbes(t *testing.T) {
	t.Helper()
	retry, kick := groupRetryGap, groupKickGap
	groupRetryGap, groupKickGap = 20*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { groupRetryGap, groupKickGap = retry, kick })
}

func groupRouting(strategy string, members ...*groupTestProxy) *core.Routing {
	tags := make([]any, 0, len(members))
	r := &core.Routing{Final: "g"}
	for _, m := range members {
		tags = append(tags, m.name)
		r.Outbounds = append(r.Outbounds, m.outbound())
	}
	r.Outbounds = append(r.Outbounds, core.Outbound{Tag: "g", Type: GroupType, Settings: map[string]any{
		"members": tags, "strategy": strategy, "probe_url": "http://" + probeHost + "/generate_204", "probe_interval_s": 5,
	}})
	return r
}

// dialName 经运行时拨一次，返回走到的成员名（成员在隧道里写自己的名字）。
func dialName(t *testing.T, r *Runtime, uid int64) string {
	t.Helper()
	conn, err := r.DialTCP(context.Background(), route.Meta{UserID: uid, Network: "tcp"}, M.ParseSocksaddrHostPort("site.test", 80))
	if err != nil {
		t.Fatalf("用户 %d 拨号失败: %v", uid, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	b, _ := io.ReadAll(conn)
	return string(b)
}

func memberUp(r *Runtime, member string) (up, found bool) {
	for _, h := range r.groupHealth() {
		if h.Member == member {
			return h.Up, true
		}
	}
	return false, false
}

func waitMember(t *testing.T, r *Runtime, member string, wantUp bool, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if up, ok := memberUp(r, member); ok && up == wantUp {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	up, _ := memberUp(r, member)
	t.Fatalf("%v 内 %s 的在线状态没变成 %v（现在 %v）", within, member, wantUp, up)
}

// fallback：首选成员坏了，这条连接当场换到下一个；检查几秒内把它判下线，之后的连接不再先试它；
// 恢复后两次检查成功回到首选。
func TestOutboundGroupFallbackFailsOverAndRecovers(t *testing.T) {
	fastGroupProbes(t)
	a, b := newGroupTestProxy(t, "a"), newGroupTestProxy(t, "b")
	r, err := Build(groupRouting("fallback", a, b))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got := dialName(t, r, 1); got != "a" {
		t.Fatalf("首选应走 a，走了 %q", got)
	}

	a.stop()
	if got := dialName(t, r, 1); got != "b" {
		t.Fatalf("a 坏了这条连接应当场换到 b，走了 %q", got)
	}
	// 拨号失败叫醒 a 的检查，连查失败 3 次即下线（不等 5 秒的检查间隔）
	waitMember(t, r, "a", false, 2*time.Second)
	if up, _ := memberUp(r, "b"); !up {
		t.Fatal("b 应在线")
	}

	a.start(t)
	// 下线后按检查间隔（5 秒）查，连续 2 次成功恢复
	waitMember(t, r, "a", true, 12*time.Second)
	if got := dialName(t, r, 1); got != "a" {
		t.Fatalf("a 恢复后应回到 a，走了 %q", got)
	}
}

// 用户反复连一个不通的目标（代理回 502）不能把成员判下线：真实拨号失败只叫醒检查，
// 检查经成员连的是检查地址，它是通的。直接按拨号失败计数时，任何一个用户就能把整组的首选成员踢掉。
func TestOutboundGroupBadTargetDoesNotDownMember(t *testing.T) {
	fastGroupProbes(t)
	a, b := newGroupTestProxy(t, "a"), newGroupTestProxy(t, "b")
	r, err := Build(groupRouting("fallback", a, b))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for i := 0; i < 20; i++ {
		_, err := r.DialTCP(context.Background(), route.Meta{UserID: 7, Network: "tcp"}, M.ParseSocksaddrHostPort(deadHost, 80))
		if err == nil {
			t.Fatal("目标不通应报错")
		}
		time.Sleep(15 * time.Millisecond)
	}
	// 叫醒的检查确实跑了（不然「没下线」证明不了什么），且都成功
	deadline := time.Now().Add(2 * time.Second)
	for a.probes.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if a.probes.Load() < 3 {
		t.Fatalf("拨号失败没叫醒检查：a 只查了 %d 次", a.probes.Load())
	}
	if up, _ := memberUp(r, "a"); !up {
		t.Fatal("用户的坏目标把成员 a 判下线了")
	}
	if got := dialName(t, r, 7); got != "a" {
		t.Fatalf("应仍走首选 a，走了 %q", got)
	}
}

// 被私网保护拒掉的连接属于这条连接本身：不换下一个成员（换了就等于绕过 direct 的私网保护，从代理成员连进内网）。
func TestOutboundGroupPrivateDestinationDoesNotFailOver(t *testing.T) {
	a := newGroupTestProxy(t, "a")
	r, err := Build(&core.Routing{Final: "g", Outbounds: []core.Outbound{a.outbound(), {Tag: "g", Type: GroupType,
		Settings: map[string]any{"members": []any{DirectTag, "a"}, "probe_url": "http://" + probeHost + "/generate_204", "probe_interval_s": 600}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = r.DialTCP(context.Background(), route.Meta{UserID: 1, Network: "tcp"}, M.ParseSocksaddrHostPort("10.0.0.1", 80))
	if !errors.Is(err, outbound.ErrPrivateDestination) {
		t.Fatalf("应报私网目标，得 %v", err)
	}
	if n := a.tunnels.Load(); n != 0 {
		t.Fatalf("私网目标被拒后不该换到成员 a（建了 %d 条隧道）", n)
	}
}

// hash：同一用户总落在同一成员，两个成员都分到用户；某成员下线只挪走落在它上面的用户。
func TestOutboundGroupHashStickyPerUser(t *testing.T) {
	fastGroupProbes(t)
	a, b := newGroupTestProxy(t, "a"), newGroupTestProxy(t, "b")
	r, err := Build(groupRouting("hash", a, b))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	first := map[int64]string{}
	for uid := int64(1); uid <= 40; uid++ {
		first[uid] = dialName(t, r, uid)
		if again := dialName(t, r, uid); again != first[uid] {
			t.Fatalf("用户 %d 两次走了 %s、%s", uid, first[uid], again)
		}
	}
	if a.tunnels.Load() == 0 || b.tunnels.Load() == 0 {
		t.Fatalf("hash 应把用户分到两个成员：a=%d b=%d", a.tunnels.Load(), b.tunnels.Load())
	}
	b.stop()
	_, _ = r.DialTCP(context.Background(), route.Meta{UserID: firstOn(first, "b"), Network: "tcp"}, M.ParseSocksaddrHostPort("site.test", 80))
	waitMember(t, r, "b", false, 2*time.Second)
	for uid, was := range first {
		if got := dialName(t, r, uid); got != "a" {
			t.Fatalf("b 下线后用户 %d（原来在 %s）走了 %q", uid, was, got)
		}
	}
}

func firstOn(m map[int64]string, member string) int64 {
	for uid, v := range m {
		if v == member {
			return uid
		}
	}
	return 0
}

func TestGroupOrderHashMovesOnlyUsersOfDownMember(t *testing.T) {
	g := &outboundGroup{tag: "g", strategy: strategyHash, members: []string{"jp", "hk", "sg"}}
	for range g.members {
		g.health = append(g.health, &memberHealth{})
	}
	first := map[int64]int{}
	counts := make([]int, 3)
	for uid := int64(1); uid <= 3000; uid++ {
		o := g.order(uid, nil)
		first[uid] = o[0]
		counts[o[0]]++
	}
	for i, c := range counts {
		if c < 800 {
			t.Fatalf("成员 %d 只分到 %d/3000", i, c)
		}
	}
	g.health[1].down.Store(true)
	for uid, was := range first {
		o := g.order(uid, nil)
		if was != 1 && o[0] != was {
			t.Fatalf("用户 %d 不在下线成员上却被挪走", uid)
		}
		if was == 1 && o[0] == 1 {
			t.Fatalf("用户 %d 仍先试下线成员", uid)
		}
		if o[len(o)-1] != 1 {
			t.Fatalf("下线成员应排在最后兜底：%v", o)
		}
	}
	var buf [maxGroupMembers]int
	if n := testing.AllocsPerRun(1000, func() { _ = g.order(42, buf[:0]) }); n != 0 {
		t.Fatalf("选成员分配了 %v 次", n)
	}
}

// 计数口径：在线时连续 3 次失败下线，中间一次成功清零；下线后连续 2 次成功恢复，中间一次失败清零。
func TestMemberHealthRecord(t *testing.T) {
	h := &memberHealth{interval: time.Minute}
	steps := []struct {
		ok       bool
		wantDown bool
	}{{false, false}, {false, false}, {true, false}, {false, false}, {false, false}, {false, true},
		{true, true}, {false, true}, {true, true}, {true, false}}
	for i, s := range steps {
		h.record(s.ok)
		if h.down.Load() != s.wantDown {
			t.Fatalf("第 %d 步后 down=%v，应为 %v", i+1, h.down.Load(), s.wantDown)
		}
	}
}

func TestBuildRejectsBadGroups(t *testing.T) {
	relay := core.Outbound{Tag: "relay", Type: "http", Settings: map[string]any{"server": "192.0.2.1", "server_port": 8080}}
	group := func(settings map[string]any) []core.Outbound {
		return []core.Outbound{relay, {Tag: "g", Type: GroupType, Settings: settings}}
	}
	cases := []struct {
		name string
		outs []core.Outbound
		want string
	}{
		{"成员不存在", group(map[string]any{"members": []any{"nope"}}), "不是可用的普通出站"},
		{"成员是 block", group(map[string]any{"members": []any{BlockTag}}), "不是可用的普通出站"},
		{"组嵌套", append(group(map[string]any{"members": []any{"relay"}}), core.Outbound{Tag: "g2", Type: GroupType, Settings: map[string]any{"members": []any{"g"}}}), "不是可用的普通出站"},
		{"没有成员", group(map[string]any{"members": []any{}}), "1 到 16"},
		{"成员重复", group(map[string]any{"members": []any{"relay", "relay"}}), "重复"},
		{"多余的键", group(map[string]any{"members": []any{"relay"}, "send_through": "192.0.2.9"}), "不认"},
		{"策略不认", group(map[string]any{"members": []any{"relay"}, "strategy": "random"}), "strategy"},
		{"检查地址 https", group(map[string]any{"members": []any{"relay"}, "probe_url": "https://example.com/204"}), "probe_url"},
		{"检查地址是本机", group(map[string]any{"members": []any{"relay"}, "probe_url": "http://127.0.0.1/204"}), "公网"},
		{"检查地址是内网", group(map[string]any{"members": []any{"relay"}, "probe_url": "http://[fd00::1]:8080/204"}), "公网"},
		{"组与后面的普通出站重名", []core.Outbound{{Tag: "g", Type: GroupType, Settings: map[string]any{"members": []any{DirectTag}}}, {Tag: "g", Type: "http", Settings: relay.Settings}}, "重复"},
		{"检查地址是 localhost", group(map[string]any{"members": []any{"relay"}, "probe_url": "http://localhost:8080/204"}), "localhost"},
		{"检查地址是 *.localhost（大写、末尾点）", group(map[string]any{"members": []any{"relay"}, "probe_url": "http://Probe.LOCALHOST./204"}), "localhost"},
		{"间隔太短", group(map[string]any{"members": []any{"relay"}, "probe_interval_s": 4}), "probe_interval_s"},
		{"间隔太长", group(map[string]any{"members": []any{"relay"}, "probe_interval_s": 601}), "probe_interval_s"},
	}
	many := make([]any, 0, maxGroupMembers+1)
	for i := 0; i <= maxGroupMembers; i++ {
		many = append(many, DirectTag)
	}
	cases = append(cases, struct {
		name string
		outs []core.Outbound
		want string
	}{"成员超过 16", group(map[string]any{"members": many}), "1 到 16"})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Build(&core.Routing{Outbounds: tc.outs, Final: "g"})
			if err == nil {
				_ = r.Close()
				t.Fatal("应拒绝")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误 %v 应含 %q", err, tc.want)
			}
		})
	}
}

// 组可以当规则的目标，也可以引用内建 direct；检查地址缺省时用公网缺省地址（这里不等它的结果）。
func TestBuildAcceptsGroupAsRuleTarget(t *testing.T) {
	r, err := Build(&core.Routing{
		Outbounds: []core.Outbound{
			{Tag: "relay", Type: "http", Settings: map[string]any{"server": "192.0.2.1", "server_port": 8080}},
			{Tag: "g", Type: GroupType, Settings: map[string]any{"members": []any{"relay", DirectTag}, "strategy": "HASH", "probe_interval_s": "600"}},
		},
		Routes: []core.Route{{Matcher: map[string]any{"domain_suffix": []any{"example.com"}}, OutboundTag: "g"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got := r.Select(route.Meta{Domain: "www.example.com"}); got != "g" {
		t.Fatalf("规则应选到组，选了 %q", got)
	}
	got := r.groupHealth()
	if len(got) != 2 || got[0] != (core.GroupMemberHealth{Group: "g", Member: "relay", Up: true}) || got[1].Member != DirectTag {
		t.Fatalf("组健康 = %+v", got)
	}
}

// 没有组的分流不起检查；有组的运行时关掉后检查循环全部退出。
func TestRuntimeProbesLifecycle(t *testing.T) {
	plain, err := Build(&core.Routing{Outbounds: []core.Outbound{{Tag: "relay", Type: "http", Settings: map[string]any{"server": "192.0.2.1", "server_port": 8080}}}})
	if err != nil {
		t.Fatal(err)
	}
	if plain.stopProbes != nil || plain.groups != nil || plain.groupHealth() != nil {
		t.Fatal("没有组时不该起检查、不该有组状态")
	}
	_ = plain.Close()

	fastGroupProbes(t)
	before := runtime.NumGoroutine()
	a, b := newGroupTestProxy(t, "a"), newGroupTestProxy(t, "b")
	for i := 0; i < 5; i++ {
		r, err := Build(groupRouting("fallback", a, b))
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
	}
	a.stop()
	b.stop()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("关掉运行时后还剩 %d 个多出来的 goroutine", n-before)
	}
}

// NativeCore.GroupHealth 读的是入站当前这一代分流；热换分流后报新一代的组，入站删了报 nil。
func TestNativeCoreGroupHealthFollowsRouting(t *testing.T) {
	fastGroupProbes(t)
	a, b := newGroupTestProxy(t, "a"), newGroupTestProxy(t, "b")
	c := NewNativeCore(nil)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	port := reserveTCPPort(t)
	cfg := &core.InboundConfig{Tag: "in", Protocol: "socks", Listen: "127.0.0.1", Port: port, Raw: map[string]any{}}
	if err := c.ApplyInbound(cfg, groupRouting("fallback", a, b)); err != nil {
		t.Fatal(err)
	}
	if got := c.GroupHealth("in"); len(got) != 2 || got[0].Member != "a" || got[1].Member != "b" {
		t.Fatalf("组健康 = %+v", got)
	}
	if err := c.SetRouting("in", nil); err != nil {
		t.Fatal(err)
	}
	if got := c.GroupHealth("in"); got != nil {
		t.Fatalf("换成没有组的分流后应为 nil：%+v", got)
	}
	if err := c.DelInbound("in"); err != nil {
		t.Fatal(err)
	}
	if got := c.GroupHealth("in"); got != nil {
		t.Fatalf("入站删了应为 nil：%+v", got)
	}
}

// DialTCP、ListenUDP 只给测试用：按 meta 选出站再经 dialTag / listenTag 拨，与 routedDataPlane 同一条拨号路径（不计审计）。
func (r *Runtime) DialTCP(ctx context.Context, meta route.Meta, destination M.Socksaddr) (net.Conn, error) {
	return r.dialTag(ctx, r.Select(meta), meta.UserID, destination)
}

func (r *Runtime) ListenUDP(ctx context.Context, meta route.Meta, destination M.Socksaddr) (net.PacketConn, error) {
	return r.listenTag(ctx, r.Select(meta), meta.UserID, destination)
}

package kernel

// UDP 会话的地址缓存（hy2 / TUIC 的 hy2UDPResolver、SS 的 lastAddr）只在同一个目标、同一次分流
// 时命中。经真入站、真 NativeCore：会话里先发 A、再换发 B、规则热换后再发 A，A 要按新分流的结果送。

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// udEchoUntil 每 200ms 重发一次 payload 到 target，等到第一个回显（UDP 丢包、SS 在后台解析期间丢包时要重发），
// 最多等 5 秒；返回回显内容，等不到为空。
func udEchoUntil(pc udpClient, target M.Socksaddr, payload string) string {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := udEchoOnce(pc, target, payload, 200*time.Millisecond); got != "" {
			return got
		}
	}
	return ""
}

// 上游是 udp4（首包 A 有 A 记录、prefer_ipv4），规则只放行 127.0.0.0/8 与 ::1：
//   - A（分流解析出 127.0.0.1、127.0.0.2）发通，送到 127.0.0.1；
//   - 换发 B（只解析出 ::1）：分流放行，但 udp4 挑不出地址、发不出去，A 的缓存留着；
//   - 规则热换成只许 127.0.0.2/32 后再发 A：目标换过，重新分流，要送到 127.0.0.2，不能照旧发往缓存里的 127.0.0.1。
//
// 热换要在 B 已经按旧规则分流之后：B 被新规则拦下的话会话没换过目标，再发 A 本来就不重新分流。信号是 B 的分流
// 问了规则解析器（数据面取定这一代规则之后才解析）。B 若被错发到 A 缓存的地址，回显 "b1" 会先于 A 的回显到达，同样判错。
func TestUDPAddrCacheBoundToRouted(t *testing.T) {
	port := twoAddrEchoUDP(t)
	v4a, v4b, v6 := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("::1")
	table := map[string][]netip.Addr{}
	protos := []string{"hysteria2", "tuic", "shadowsocks"}
	for _, name := range protos {
		table["a-"+name+".test"] = []netip.Addr{v4a, v4b}
		table["b-"+name+".test"] = []netip.Addr{v6}
	}
	rl := useRuleResolver(t, &countingUpstream{table: table})
	allow := func(cidrs ...any) *core.Routing {
		return routedRouting(outbound.StrategyPreferIPv4, BlockTag, core.Route{Matcher: map[string]any{"ip_cidr": cidrs}, OutboundTag: "d"})
	}
	for i, proto := range udpFamilyProtos(M.Socksaddr{}) {
		if !slices.Contains(protos, proto.name) {
			continue
		}
		t.Run(proto.name, func(t *testing.T) {
			t.Parallel()
			a := M.Socksaddr{Fqdn: "a-" + proto.name + ".test", Port: port}
			b := M.Socksaddr{Fqdn: "b-" + proto.name + ".test", Port: port}
			user := core.User{ID: int64(7800 + i), UUID: fmt.Sprintf("5d3c1b2a-4e5f-4a6b-9c7d-8e9f0a1b78%02d", i)}
			c, inPort, tag := udStartCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: allow("127.0.0.0/8", "::1/128")}, []core.User{user})
			pc := proto.open(t, proto.inbound, inPort, user)
			if got := udEchoUntil(pc, a, "a"); got != "a1" {
				t.Fatalf("A 回显 %q，期望 \"a1\"（送到 127.0.0.1）", got)
			}
			// 先把 B 放进规则解析器的缓存（直接问底下那层，不计数）：SS 的复查在共用读循环里只查缓存，没命中的
			// 第一包按「等解析」丢掉、会话不换目标。缓存热了，hy2 / TUIC 与 SS 都是一包就按旧规则分流完。
			if _, err := rl.inner.LookupNetIP(t.Context(), "ip", b.Fqdn); err != nil {
				t.Fatal(err)
			}
			_, _ = pc.WriteTo([]byte("b"), b)
			udWait(t, func() (bool, string) {
				n := rl.asked(b.Fqdn)
				return n >= 1, fmt.Sprintf("B 的分流问了解析器 %d 次，期望 1 次", n)
			})
			if err := c.SetRouting(tag, allow("127.0.0.2/32")); err != nil {
				t.Fatal(err)
			}
			if got := udEchoUntil(pc, a, "a"); got != "a2" {
				t.Fatalf("热换规则后 A 回显 %q，期望 \"a2\"（按新分流送到 127.0.0.2，不能用缓存里的 127.0.0.1）", got)
			}
		})
	}
}

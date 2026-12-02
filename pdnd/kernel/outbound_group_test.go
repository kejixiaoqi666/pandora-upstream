package kernel

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

func TestMemberHealthTransitions(t *testing.T) {
	var h memberHealth
	h.report(false)
	h.report(false)
	h.report(true) // 中间成功把连续失败清零
	h.report(false)
	h.report(false)
	if h.down.Load() {
		t.Fatal("连续失败没到 3 次就下线了")
	}
	if !h.report(false) || !h.down.Load() {
		t.Fatal("连续 3 次失败应下线")
	}
	h.report(true)
	h.report(false) // 下线期间失败把连续成功清零
	h.report(true)
	if !h.down.Load() {
		t.Fatal("连续成功没到 2 次就恢复了")
	}
	if !h.report(true) || h.down.Load() {
		t.Fatal("连续 2 次成功应恢复")
	}
}

func testGroup(strategy groupStrategy, members ...string) *outboundGroup {
	g := &outboundGroup{tag: "g", strategy: strategy}
	for _, m := range members {
		g.members = append(g.members, m)
		g.health = append(g.health, &memberHealth{})
	}
	return g
}

func TestGroupOrderFallback(t *testing.T) {
	g := testGroup(strategyFallback, "a", "b", "c")
	if got := g.order(1, nil); !equalInts(got, []int{0, 1, 2}) {
		t.Fatalf("order = %v", got)
	}
	g.health[0].down.Store(true)
	if got := g.order(1, nil); !equalInts(got, []int{1, 2, 0}) {
		t.Fatalf("第一个下线后 order = %v，应先走健康的、下线的兜底", got)
	}
}

func TestGroupOrderHashStableAndMinimalMove(t *testing.T) {
	g := testGroup(strategyHash, "jp", "hk", "sg")
	first := map[int64]int{}
	counts := make([]int, 3)
	for uid := int64(1); uid <= 3000; uid++ {
		o := g.order(uid, nil)
		if len(o) != 3 {
			t.Fatalf("order 长度 %d", len(o))
		}
		first[uid] = o[0]
		counts[o[0]]++
		if again := g.order(uid, nil); again[0] != o[0] {
			t.Fatal("同一用户两次选到不同成员")
		}
	}
	for i, c := range counts {
		if c < 800 {
			t.Fatalf("成员 %d 只分到 %d/3000，分布太偏", i, c)
		}
	}
	// hk 下线：只有原来落在 hk 的用户换成员
	g.health[1].down.Store(true)
	for uid, was := range first {
		now := g.order(uid, nil)[0]
		if was != 1 && now != was {
			t.Fatalf("用户 %d 不在下线成员上却被挪走", uid)
		}
		if was == 1 && now == 1 {
			t.Fatalf("用户 %d 仍落在下线成员上", uid)
		}
	}
	// 恢复后回原位
	g.health[1].down.Store(false)
	for uid, was := range first {
		if g.order(uid, nil)[0] != was {
			t.Fatalf("用户 %d 恢复后没回原位", uid)
		}
	}
}

func TestGroupOrderNoAlloc(t *testing.T) {
	g := testGroup(strategyHash, "a", "b", "c", "d")
	var buf [maxGroupMembers]int
	if n := testing.AllocsPerRun(1000, func() { _ = g.order(42, buf[:0]) }); n != 0 {
		t.Fatalf("order 分配了 %v 次", n)
	}
}

func TestParseGroupRejects(t *testing.T) {
	isMember := func(tag string) bool { return tag == "direct" || tag == "relay" || tag == BlockTag }
	health := func(string) *memberHealth { return &memberHealth{} }
	cases := []struct {
		name     string
		settings map[string]any
		want     string
	}{
		{"缺成员", map[string]any{}, "缺少 members"},
		{"未知成员", map[string]any{"members": []any{"nope"}}, "不是可用的普通出站"},
		{"block 当成员", map[string]any{"members": []any{"block"}}, "不是可用的普通出站"},
		{"重复成员", map[string]any{"members": []any{"direct", "direct"}}, "为空或重复"},
		{"策略不支持", map[string]any{"members": []any{"direct"}, "strategy": "random"}, "不支持"},
		{"https 检查地址", map[string]any{"members": []any{"direct"}, "probe_url": "https://example.com/"}, "probe_url"},
		{"检查间隔太短", map[string]any{"members": []any{"direct"}, "probe_interval_s": float64(1)}, "probe_interval_s"},
		{"检查间隔非整数", map[string]any{"members": []any{"direct"}, "probe_interval_s": 7.5}, "probe_interval_s"},
	}
	for _, c := range cases {
		_, err := parseGroup(core.Outbound{Tag: "g", Type: GroupType, Settings: c.settings}, isMember, health)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: err = %v，应含 %q", c.name, err, c.want)
		}
	}
	g, err := parseGroup(core.Outbound{Tag: "g", Type: GroupType, Settings: map[string]any{
		"members": []any{"relay", "direct"}, "strategy": "hash", "probe_url": "http://example.com:8080/gen?x=1", "probe_interval_s": float64(10),
	}}, isMember, health)
	if err != nil {
		t.Fatal(err)
	}
	if g.strategy != strategyHash || g.interval != 10*time.Second || g.probe.path != "/gen?x=1" || g.probe.dest.Port != 8080 {
		t.Fatalf("解析结果不对：%+v", g)
	}
}

func TestBuildRejectsNestedGroup(t *testing.T) {
	_, err := Build(&core.Routing{Outbounds: []core.Outbound{
		{Tag: "g1", Type: GroupType, Settings: map[string]any{"members": []any{"direct"}}},
		{Tag: "g2", Type: GroupType, Settings: map[string]any{"members": []any{"g1"}}},
	}})
	if err == nil || !strings.Contains(err.Error(), "不是可用的普通出站") {
		t.Fatalf("组嵌套应拒绝，err = %v", err)
	}
}

// 组做 final：第一个成员（指向关闭端口的 socks 中转）拨不通就立刻换 direct，连续 3 次后下线，之后直接走 direct。
func TestGroupFailoverEndToEnd(t *testing.T) {
	outbound.SetBlockPrivateDestinations(false)
	defer outbound.SetBlockPrivateDestinations(true)

	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		for {
			c, err := target.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "hi")
			_ = c.Close()
		}
	}()
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := dead.Addr().(*net.TCPAddr).Port
	_ = dead.Close()

	rt, err := Build(&core.Routing{
		Outbounds: []core.Outbound{
			{Tag: "relay", Type: "socks5", Settings: map[string]any{"server": "127.0.0.1", "server_port": float64(deadPort)}},
			{Tag: "best", Type: GroupType, Settings: map[string]any{"members": []any{"relay", "direct"}, "probe_interval_s": float64(600)}},
		},
		Final: "best",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	dest := M.ParseSocksaddr(target.Addr().String())
	for i := 0; i < groupDownAfter; i++ {
		c, err := rt.DialTCP(context.Background(), route.Meta{Network: "tcp", UserID: 7}, dest)
		if err != nil {
			t.Fatalf("第 %d 次：组应切到 direct，err = %v", i+1, err)
		}
		_ = c.Close()
	}
	h := rt.groupHealth()
	if len(h) != 2 || h[0].Member != "relay" || h[0].Up || !h[1].Up {
		t.Fatalf("连续失败 %d 次后 relay 应下线：%+v", groupDownAfter, h)
	}
}

func TestProbeOnceWants204(t *testing.T) {
	outbound.SetBlockPrivateDestinations(false)
	defer outbound.SetBlockPrivateDestinations(true)
	status := http.StatusNoContent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	port, _ := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])

	rt, err := Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	target, err := parseProbeURL("http://127.0.0.1:" + strconv.Itoa(port) + "/generate_204")
	if err != nil {
		t.Fatal(err)
	}
	if !rt.probeOnce(context.Background(), DirectTag, target) {
		t.Fatal("204 应判健康")
	}
	status = http.StatusOK
	if rt.probeOnce(context.Background(), DirectTag, target) {
		t.Fatal("200 不应判健康")
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

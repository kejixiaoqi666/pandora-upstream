package kernel

// 按用户连接数上限（conn_quota.go）：名额表本身，以及经真 NativeCore（真入站、真 Runtime、直连出站的租约）
// 测上限、关闭钩子归还名额、拨号失败当场归还、并发与反复连断。规则卡（12-01 定，待拍板清单第 106 项）
// 的例子 A、B、D 原样写成用例，数字照抄；C 在面板、E 是旧节点端，见 PR 描述。用户与口令全是虚构的。

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mux "github.com/sagernet/sing-mux"
	hy2 "github.com/sagernet/sing-quic/hysteria2"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// openFor 是用户此刻占着的名额数。
func (q *connQuota) openFor(uid int64) int {
	v, ok := q.users.Load(uid)
	if !ok {
		return 0
	}
	return int(v.(*userConnQuota).open.Load())
}

func TestConnQuotaTable(t *testing.T) {
	var q connQuota
	if rel, ok := q.acquire(0); !ok || rel != nil {
		t.Fatal("匿名连接不计数、直接放行")
	}
	q.setUsers([]core.User{{ID: 7, ConnLimit: 2}, {ID: 8}})
	r1, ok1 := q.acquire(7)
	r2, ok2 := q.acquire(7)
	if !ok1 || !ok2 || r1 == nil || r2 == nil {
		t.Fatal("上限 2 内的两条应放行")
	}
	if _, ok := q.acquire(7); ok {
		t.Fatal("第三条应被拒")
	}
	r8, ok := q.acquire(8)
	if !ok || r8 == nil || q.openFor(8) != 1 {
		t.Fatal("上限 0 的用户不限，但照样计数")
	}
	r8()
	r1()
	r1() // 重复归还只算一次
	r3, ok := q.acquire(7)
	if !ok {
		t.Fatal("还了一条后应能再开一条")
	}
	if _, ok := q.acquire(7); ok {
		t.Fatal("重复归还不能多出名额")
	}
	// 上限调低不踢已占的：开着 2 条、上限改 1，要还到 0 条才放行。
	q.setUsers([]core.User{{ID: 7, ConnLimit: 1}})
	r2()
	if _, ok := q.acquire(7); ok {
		t.Fatal("上限 1、开着 1 条，应拒")
	}
	r3()
	if _, ok := q.acquire(7); !ok {
		t.Fatal("开着的降到 0 条应放行")
	}
	q.setUsers([]core.User{{ID: 7}})
	for i := 0; i < 5; i++ {
		if _, ok := q.acquire(7); !ok {
			t.Fatal("上限改成 0 后应不限")
		}
	}
}

// 不限期间开着的连接照样计数：改成有上限后，要等开着的降到上限以下才放行（GPT 审查阻塞 1）。
func TestConnQuotaUnlimitedThenLimitedCountsOpen(t *testing.T) {
	var q connQuota
	q.setUsers([]core.User{{ID: 7}})
	var rels []func()
	for i := 0; i < 3; i++ {
		rel, ok := q.acquire(7)
		if !ok {
			t.Fatal("不限时应放行")
		}
		rels = append(rels, rel)
	}
	q.setUsers([]core.User{{ID: 7, ConnLimit: 1}})
	for i, rel := range rels {
		if _, ok := q.acquire(7); ok {
			t.Fatalf("改成上限 1、开着 %d 条，应拒", 3-i)
		}
		rel()
	}
	if _, ok := q.acquire(7); !ok {
		t.Fatal("开着的降到 0 条应放行")
	}
}

// 同一面板作用域的入站共用一份名额，不同面板各一份（用户 ID 会重复）。
func TestConnQuotaScopeSharedPerPanel(t *testing.T) {
	c := NewNativeCore(nil)
	a, b := c.connQuotaFor("0000000a/n1"), c.connQuotaFor("0000000a/n2")
	other, single := c.connQuotaFor("0000000b/n1"), c.connQuotaFor("n1")
	if a != b || a == other || a == single || single != c.connQuotaFor("n2") {
		t.Fatal("名额按面板作用域共用")
	}
}

// 并发占还：任何时刻占着的不超过上限，结束后计数回到 0，之后恰好放行上限条。
func TestConnQuotaConcurrentNeverExceedsLimit(t *testing.T) {
	const limit = 5
	var q connQuota
	q.setUsers([]core.User{{ID: 9, ConnLimit: limit}})
	var held, peak atomic.Int32
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 2000; i++ {
				rel, ok := q.acquire(9)
				if !ok {
					continue
				}
				n := held.Add(1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				runtime.Gosched()
				held.Add(-1)
				rel()
				rel()
			}
		}()
	}
	wg.Wait()
	if p := peak.Load(); p > limit {
		t.Fatalf("同时占着 %d 条，超过上限 %d", p, limit)
	}
	if n := q.openFor(9); n != 0 {
		t.Fatalf("全部归还后计数 = %d，应 0", n)
	}
	for i := 0; i < limit; i++ {
		if _, ok := q.acquire(9); !ok {
			t.Fatalf("第 %d 条应放行", i+1)
		}
	}
	if _, ok := q.acquire(9); ok {
		t.Fatal("第 limit+1 条应被拒")
	}
}

// quotaCore 是一个按需加入站的真 NativeCore（直连出站，放开回环目标）。
type quotaCore struct {
	t *testing.T
	c *NativeCore
	// routing 是 add 装入站时带的分流（nil 为全部直连）。
	routing *core.Routing
}

// quotaRoutings：同一用例再在「有应用层协议条件」的分流下跑一遍，这时数据面先嗅探再建上游（#117）。limit 非 0 时
// 改用这个连接数上限：「嗅探后拦截」放宽到 2，让新目标走到嗅探后的拦截、而不是先被上限拒。
var quotaRoutings = []struct {
	name    string
	routing *core.Routing
	limit   int
}{
	{"直连", nil, 0},
	{"先嗅探", &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: DirectTag}}}, 0},
	{"嗅探后拦截", &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag}}}, 2},
}

func newQuotaCore(t *testing.T) *quotaCore {
	t.Helper()
	allowLoopbackTargets(t)
	c := NewNativeCore(nil)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &quotaCore{t: t, c: c}
}

// add 装一个入站并装上名单，返回端口。
func (q *quotaCore) add(tag, proto string, raw map[string]any, users []core.User) int {
	q.t.Helper()
	port := reserveTCPAndUDPPort(q.t)
	cfg := &core.InboundConfig{Tag: tag, Protocol: proto, Listen: "127.0.0.1", Port: port, Raw: raw}
	if err := q.c.ApplyInboundWithUsers(cfg, q.routing, users); err != nil {
		q.t.Fatal(err)
	}
	return port
}

// waitOpen 等用户占着的名额到 want（上游关闭在转发收尾时异步发生）。
func (q *quotaCore) waitOpen(tag string, uid int64, want int) {
	q.t.Helper()
	quota := q.c.connQuotaFor(tag)
	if ok, why := waitFor(5*time.Second, func() (bool, string) {
		n := quota.openFor(uid)
		return n == want, fmt.Sprintf("占着 %d 条，期望 %d", n, want)
	}); !ok {
		q.t.Fatal(why)
	}
}

// openVLESS 建一条经 VLESS 到 target 的连接并回显一次；被拒（上游拨不出去）返回错误。
func openVLESS(port int, user core.User, target *net.TCPAddr, payload string) (net.Conn, error) {
	conn, err := dialLifecycleVLESS(port, user, target)
	if err != nil {
		return nil, err
	}
	if err := echoOnce(conn, payload); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func closeAll(conns []net.Conn) {
	for _, c := range conns {
		_ = c.Close()
	}
}

// TCP 经真入站：满了拒、别的用户不受影响、关了还、拨号失败当场还。
func TestConnQuotaNativeCoreTCP(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	limited := core.User{ID: 6100, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6100", ConnLimit: 3}
	free := core.User{ID: 6101, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6101"}
	q := newQuotaCore(t)
	port := q.add("cq-tcp", "vless", map[string]any{"network": "tcp"}, []core.User{limited, free})

	var conns []net.Conn
	defer func() { closeAll(conns) }()
	for i := 0; i < 3; i++ {
		c, err := openVLESS(port, limited, echo.addr(), fmt.Sprintf("cq-%d", i))
		if err != nil {
			t.Fatalf("上限 3 内的第 %d 条：%v", i+1, err)
		}
		conns = append(conns, c)
	}
	q.waitOpen("cq-tcp", limited.ID, 3)
	if c, err := openVLESS(port, limited, echo.addr(), "cq-4"); err == nil {
		_ = c.Close()
		t.Fatal("第 4 条应被拒")
	}
	other, err := openVLESS(port, free, echo.addr(), "cq-free")
	if err != nil {
		t.Fatalf("不限的用户不受影响：%v", err)
	}
	_ = other.Close()

	// 关掉一条：名额经出站租约的关闭钩子还回来，再开一条。
	_ = conns[0].Close()
	conns = conns[1:]
	q.waitOpen("cq-tcp", limited.ID, 2)
	again, err := openVLESS(port, limited, echo.addr(), "cq-again")
	if err != nil {
		t.Fatalf("关了一条后应能再开：%v", err)
	}
	conns = append(conns, again)

	// 拨号失败（目标端口没人听）当场还：满额时关一条，连拨 5 次死端口后，仍能开出那一条。
	_ = conns[0].Close()
	conns = conns[1:]
	q.waitOpen("cq-tcp", limited.ID, 2)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	for i := 0; i < 5; i++ {
		if c, err := openVLESS(port, limited, dead, "dead"); err == nil {
			_ = c.Close()
			t.Fatal("连已关的端口应失败")
		}
	}
	if n := q.c.connQuotaFor("cq-tcp").openFor(limited.ID); n != 2 {
		t.Fatalf("拨号失败后占着 %d 条，应仍是 2", n)
	}
	last, err := openVLESS(port, limited, echo.addr(), "cq-last")
	if err != nil {
		t.Fatalf("拨号失败的名额应已还：%v", err)
	}
	conns = append(conns, last)
}

// 并发反复连断：8 个客户端各连断 25 次（上限 4，超额的被拒），结束后计数回到 0，之后恰好再放行 4 条。
func TestConnQuotaNativeCoreChurn(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	user := core.User{ID: 6200, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6200", ConnLimit: 4}
	q := newQuotaCore(t)
	port := q.add("cq-churn", "vless", map[string]any{"network": "tcp"}, []core.User{user})

	var ok, rejected atomic.Int32
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				c, err := openVLESS(port, user, echo.addr(), fmt.Sprintf("churn-%d-%d", g, i))
				if err != nil {
					rejected.Add(1)
					continue
				}
				ok.Add(1)
				_ = c.Close()
			}
		}(g)
	}
	wg.Wait()
	if ok.Load() == 0 {
		t.Fatal("并发连断应有成功的")
	}
	q.waitOpen("cq-churn", user.ID, 0)
	var conns []net.Conn
	defer func() { closeAll(conns) }()
	for i := 0; i < 4; i++ {
		c, err := openVLESS(port, user, echo.addr(), fmt.Sprintf("after-%d", i))
		if err != nil {
			t.Fatalf("连断之后第 %d 条应放行（计数漂移？）：%v", i+1, err)
		}
		conns = append(conns, c)
	}
	if c, err := openVLESS(port, user, echo.addr(), "after-5"); err == nil {
		_ = c.Close()
		t.Fatal("第 5 条应被拒")
	}
	t.Logf("连断成功 %d 次、被拒 %d 次", ok.Load(), rejected.Load())
}

// hy2UDPSession 在一个 hy2 客户端上开一个 UDP 会话并回显一次。
func hy2UDPSession(client *hy2.Client, echo *udpWiringEcho) (net.PacketConn, error) {
	pc, err := client.ListenPacket(context.Background())
	if err != nil {
		return nil, err
	}
	if err := deviceWiringUDPEcho(pc, M.SocksaddrFromNet(echo.addr()), echo.nextPayload()); err != nil {
		_ = pc.Close()
		return nil, err
	}
	return pc, nil
}

// 规则卡例子 A：版本 max_conns=64。用户在 vless 入站开 40 条 TCP，在 hy2 入站开 24 个 UDP 会话，合计 64。
// 第 65 条不管走哪个入站、TCP 还是 UDP 都被拒。关掉 1 条后再连就能成功。另一台机器上他照样能开 64 条。
func TestConnQuotaExampleA(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	udpEcho := startUDPWiringEcho(t)
	user := core.User{ID: 6300, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6300", ConnLimit: 64}
	q := newQuotaCore(t)
	vlessPort := q.add("cq-a-vless", "vless", map[string]any{"network": "tcp"}, []core.User{user})
	hy2Port := q.add("cq-a-hy2", "hysteria2", deviceWiringTLSRaw(map[string]any{"network": "udp"})(t), []core.User{user})

	var conns []net.Conn
	defer func() { closeAll(conns) }()
	for i := 0; i < 40; i++ {
		c, err := openVLESS(vlessPort, user, echo.addr(), fmt.Sprintf("a-tcp-%d", i))
		if err != nil {
			t.Fatalf("第 %d 条 TCP：%v", i+1, err)
		}
		conns = append(conns, c)
	}
	newClient := func() *hy2.Client {
		t.Helper()
		client, err := hy2.NewClient(hy2.ClientOptions{
			Context: context.Background(), Dialer: outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil),
			ServerAddress: M.ParseSocksaddrHostPort("127.0.0.1", uint16(hy2Port)),
			Password:      user.UUID, TLSConfig: deviceWiringQUICClientTLS(),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.CloseWithError(nil) })
		return client
	}
	// 23 个会话在一个客户端上，第 24 个单开一个客户端：hy2 的 UDP 会话没有关闭报文，关客户端才收尾，后面靠它测 UDP 归还。
	client, lone := newClient(), newClient()
	var sessions []net.PacketConn
	defer func() {
		for _, s := range sessions {
			_ = s.Close()
		}
	}()
	for i := 0; i < 24; i++ {
		on := client
		if i == 23 {
			on = lone
		}
		s, err := hy2UDPSession(on, udpEcho)
		if err != nil {
			t.Fatalf("第 %d 个 UDP 会话：%v", i+1, err)
		}
		sessions = append(sessions, s)
	}
	q.waitOpen("cq-a-vless", user.ID, 64)

	if c, err := openVLESS(vlessPort, user, echo.addr(), "a-tcp-65"); err == nil {
		_ = c.Close()
		t.Fatal("第 65 条走 vless TCP 应被拒")
	}
	if s, err := hy2UDPSession(client, udpEcho); err == nil {
		_ = s.Close()
		t.Fatal("第 65 条走 hy2 UDP 应被拒")
	}
	if n := q.c.connQuotaFor("cq-a-hy2").openFor(user.ID); n != 64 {
		t.Fatalf("被拒的不占名额：占着 %d 条，应 64", n)
	}

	_ = conns[0].Close()
	conns = conns[1:]
	q.waitOpen("cq-a-vless", user.ID, 63)
	c, err := openVLESS(vlessPort, user, echo.addr(), "a-tcp-again")
	if err != nil {
		t.Fatalf("关掉 1 条后再连应成功：%v", err)
	}
	conns = append(conns, c)

	// UDP 会话关了同样还：关掉单开的那个客户端（第 24 个会话），再开一个 UDP 会话。
	_ = lone.CloseWithError(nil)
	q.waitOpen("cq-a-hy2", user.ID, 63)
	s, err := hy2UDPSession(client, udpEcho)
	if err != nil {
		t.Fatalf("UDP 会话关了应还名额：%v", err)
	}
	sessions = append(sessions, s)

	// 另一台机器（另一个内核）各算各的：这台占满时那台照样能开。
	q2 := newQuotaCore(t)
	port2 := q2.add("cq-a-vless", "vless", map[string]any{"network": "tcp"}, []core.User{user})
	c2, err := openVLESS(port2, user, echo.addr(), "a-other-machine")
	if err != nil {
		t.Fatalf("另一台机器应不受这台的名额影响：%v", err)
	}
	conns = append(conns, c2)
}

// 规则卡例子 B：一条 vless mux 连接里开 10 个子流，算 10 条，不算 1 条。
func TestConnQuotaExampleBMuxStreamsCountEach(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	user := core.User{ID: 6400, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6400", ConnLimit: 10}
	q := newQuotaCore(t)
	port := q.add("cq-b", "vless", map[string]any{"network": "tcp"}, []core.User{user})
	dialer := &singMuxTestDialer{dial: func(destination M.Socksaddr) (net.Conn, error) { return dialSingMuxVLESS(port, user, destination) }}
	client, err := mux.NewClient(mux.Options{Dialer: dialer, Protocol: "h2mux", MaxConnections: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	open := func(payload string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, err := client.DialContext(ctx, "tcp", M.SocksaddrFromNet(echo.addr()))
		if err != nil {
			return nil, err
		}
		if err := echoOnce(conn, payload); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
	var streams []net.Conn
	defer func() { closeAll(streams) }()
	for i := 0; i < 10; i++ {
		s, err := open(fmt.Sprintf("b-%d", i))
		if err != nil {
			t.Fatalf("第 %d 个子流：%v", i+1, err)
		}
		streams = append(streams, s)
	}
	q.waitOpen("cq-b", user.ID, 10)
	if s, err := open("b-11"); err == nil {
		_ = s.Close()
		t.Fatal("第 11 个子流应被拒：mux 里每个子流各算一条")
	}
	if n := dialer.dials.Load(); n != 1 {
		t.Fatalf("所有子流应只占 1 条外层连接，实际 %d 条", n)
	}
	_ = streams[0].Close()
	streams = streams[1:]
	q.waitOpen("cq-b", user.ID, 9)
	s, err := open("b-again")
	if err != nil {
		t.Fatalf("关掉一个子流后应能再开（同一条外层连接）：%v", err)
	}
	streams = append(streams, s)
}

// 规则卡例子 D：上限 64 改成 32（名单推到节点）。开着 50 条，一条不踢；之后要等开着的降到 31 条才能再连。
func TestConnQuotaExampleDLoweringKeepsOpenConns(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	user := core.User{ID: 6500, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6500", ConnLimit: 64}
	q := newQuotaCore(t)
	port := q.add("cq-d", "vless", map[string]any{"network": "tcp"}, []core.User{user})
	var conns []net.Conn
	defer func() { closeAll(conns) }()
	for i := 0; i < 50; i++ {
		c, err := openVLESS(port, user, echo.addr(), fmt.Sprintf("d-%d", i))
		if err != nil {
			t.Fatalf("第 %d 条：%v", i+1, err)
		}
		conns = append(conns, c)
	}
	lowered := user
	lowered.ConnLimit = 32
	if err := q.c.UpsertUsers("cq-d", []core.User{lowered}); err != nil {
		t.Fatal(err)
	}
	for i, c := range conns {
		if err := echoOnce(c, fmt.Sprintf("d-still-%d", i)); err != nil {
			t.Fatalf("调低上限后第 %d 条被踢了：%v", i+1, err)
		}
	}
	if c, err := openVLESS(port, user, echo.addr(), "d-51"); err == nil {
		_ = c.Close()
		t.Fatal("开着 50 条、上限 32，新连接应被拒")
	}
	// 关到 32 条仍拒，关到 31 条放行。
	closeAll(conns[:18])
	conns = conns[18:]
	q.waitOpen("cq-d", user.ID, 32)
	if c, err := openVLESS(port, user, echo.addr(), "d-at-32"); err == nil {
		_ = c.Close()
		t.Fatal("开着 32 条、上限 32，新连接应被拒")
	}
	_ = conns[0].Close()
	conns = conns[1:]
	q.waitOpen("cq-d", user.ID, 31)
	c, err := openVLESS(port, user, echo.addr(), "d-at-31")
	if err != nil {
		t.Fatalf("开着 31 条、上限 32，应放行：%v", err)
	}
	conns = append(conns, c)
	if c, err := openVLESS(port, user, echo.addr(), "d-33"); err == nil {
		_ = c.Close()
		t.Fatal("又到 32 条，应拒")
	}
}

// 套餐由不限改成上限 1（名单推到节点）时，不限期间开着的 3 条照样算数：一条不踢，第 4 条被拒，
// 关到 0 条才放行（GPT 审查阻塞 1）。
func TestConnQuotaNativeCoreUnlimitedThenLimited(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	user := core.User{ID: 6600, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6600"}
	q := newQuotaCore(t)
	port := q.add("cq-u2l", "vless", map[string]any{"network": "tcp"}, []core.User{user})
	var conns []net.Conn
	defer func() { closeAll(conns) }()
	for i := 0; i < 3; i++ {
		c, err := openVLESS(port, user, echo.addr(), fmt.Sprintf("u-%d", i))
		if err != nil {
			t.Fatalf("不限时第 %d 条：%v", i+1, err)
		}
		conns = append(conns, c)
	}
	limited := user
	limited.ConnLimit = 1
	if err := q.c.UpsertUsers("cq-u2l", []core.User{limited}); err != nil {
		t.Fatal(err)
	}
	for i, c := range conns {
		if err := echoOnce(c, fmt.Sprintf("u-still-%d", i)); err != nil {
			t.Fatalf("改成有上限后第 %d 条被踢了：%v", i+1, err)
		}
	}
	for left := 3; left > 0; left-- {
		if c, err := openVLESS(port, user, echo.addr(), fmt.Sprintf("u-over-%d", left)); err == nil {
			_ = c.Close()
			t.Fatalf("开着 %d 条、上限 1，新连接应被拒", left)
		}
		_ = conns[0].Close()
		conns = conns[1:]
		q.waitOpen("cq-u2l", user.ID, left-1)
	}
	c, err := openVLESS(port, user, echo.addr(), "u-at-0")
	if err != nil {
		t.Fatalf("开着的降到 0 条应放行：%v", err)
	}
	conns = append(conns, c)
}

// 入站同时开了节点总带宽（node_bandwidth.go 的连接包在出站租约外面）：名额照样随关闭归还，跑几轮不漂移。
func TestConnQuotaWithNodeBandwidth(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	user := core.User{ID: 6900, UUID: "6a0d7e8c-4b1f-4f7a-9a51-0c1d2e3f6900", ConnLimit: 3}
	q := newQuotaCore(t)
	port := q.add("cq-bw", "vless", map[string]any{"network": "tcp", "bandwidth_limit_mbps": 100}, []core.User{user})
	if in := q.c.inbounds["cq-bw"]; in == nil || in.plane == nil || in.plane.bw == nil {
		t.Fatal("这个入站应开着总带宽")
	}
	for round := 0; round < 5; round++ {
		var conns []net.Conn
		for i := 0; i < 3; i++ {
			c, err := openVLESS(port, user, echo.addr(), fmt.Sprintf("bw-%d-%d", round, i))
			if err != nil {
				closeAll(conns)
				t.Fatalf("第 %d 轮第 %d 条应放行：%v", round+1, i+1, err)
			}
			conns = append(conns, c)
		}
		if c, err := openVLESS(port, user, echo.addr(), "bw-over"); err == nil {
			_ = c.Close()
			closeAll(conns)
			t.Fatalf("第 %d 轮第 4 条应被拒", round+1)
		}
		closeAll(conns)
		q.waitOpen("cq-bw", user.ID, 0)
	}
}

// 被拒的连接按 limit 分类上报（不算敌意，防御层不计）。
func TestConnQuotaErrorIsLimit(t *testing.T) {
	if got := base.ClassifyConnError(errConnLimit); got != base.ConnErrLimit {
		t.Fatalf("分类 = %q，期望 limit", got)
	}
	if scenarioFor(ConnError{Err: errConnLimit}) != ScenarioNone {
		t.Fatal("超限不该算防御信号")
	}
}

// 要嗅探的连接（#117）同样在嗅探之前占名额、超限由 DialTCP / ListenUDP 当场拒（不进嗅探包装：包装里异步失败会让
// 已收下的字节照计流量、让 UDP 会话收掉整条会话）；嗅探中就关掉的由包装归还，建成的随上游租约归还。
func TestConnQuotaSniffedConnCountsBeforeSniff(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	dest := M.SocksaddrFrom(netip.MustParseAddr("127.0.0.1"), uint16(srv.ln.Addr().(*net.TCPAddr).Port))
	plane := sniffTestPlane(t,
		core.Route{Matcher: map[string]any{"app_protocol": "bittorrent"}, OutboundTag: BlockTag},
		core.Route{Matcher: map[string]any{"network": "udp", "app_protocol": "quic"}, OutboundTag: DirectTag})
	plane.quota = &connQuota{}
	plane.quota.setUsers([]core.User{{ID: 7100, ConnLimit: 1}})
	meta := route.Meta{IP: dest.Addr, Port: dest.Port, Network: "tcp", Protocol: "vless", UserID: 7100}
	udpMeta := meta
	udpMeta.Network = "udp"
	hello := sniffClientHello(t, "www.example.com")
	dial := func() net.Conn {
		t.Helper()
		conn, err := plane.DialTCP(context.Background(), meta, dest)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := conn.(*sniffConn); !ok {
			t.Fatalf("应先嗅探，得到 %T", conn)
		}
		return conn
	}
	waitOpen := func(want int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for plane.quota.openFor(7100) != want {
			if time.Now().After(deadline) {
				t.Fatalf("占着的名额 = %d，期望 %d", plane.quota.openFor(7100), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	overLimit := func(what string) {
		t.Helper()
		if c, err := plane.DialTCP(context.Background(), meta, dest); !errors.Is(err, errConnLimit) || base.ClassifyConnError(err) != base.ConnErrLimit {
			if c != nil {
				_ = c.Close()
			}
			t.Fatalf("%s：TCP 应当场被上限拒（分类 limit），得到 %T %v", what, c, err)
		}
		if c, err := plane.ListenUDP(context.Background(), udpMeta, dest); !errors.Is(err, errConnLimit) {
			if c != nil {
				_ = c.Close()
			}
			t.Fatalf("%s：UDP 应当场被上限拒，得到 %T %v", what, c, err)
		}
	}

	sniffing := dial()
	waitOpen(1) // 嗅探中就占
	overLimit("嗅探中")
	_ = sniffing.Close()
	waitOpen(0) // 没建上游就关：包装归还

	first := dial()
	if _, err := first.Write(hello); err != nil {
		t.Fatal(err)
	}
	srv.accept(t)
	waitOpen(1)
	overLimit("已建上游")
	_ = first.Close()
	waitOpen(0) // 建成的随租约归还，包装再还不重复（不会减成负数，见 userConnQuota.release）

	udp, err := plane.ListenUDP(context.Background(), udpMeta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := udp.(*sniffPacketConn); !ok {
		t.Fatalf("UDP 应先嗅探，得到 %T", udp)
	}
	waitOpen(1)
	_ = udp.Close()
	waitOpen(0)
}

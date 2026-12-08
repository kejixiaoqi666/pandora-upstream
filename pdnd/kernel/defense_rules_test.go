package kernel

import (
	"crypto/ed25519"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"

	"github.com/aegispanel/nodeapi/defrules"

	"github.com/aegispanel/nodeagent/core"
)

// 规则包的节点侧（defense_rules.go）：验签与公钥钉住、断路器、accept 之后的丢弃与 never-block。
// 全局状态（规则表、计数）每个用例开头清掉，结束时再清一次。

var rulesT0 = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

func resetRules(t *testing.T) {
	t.Helper()
	clear := func() {
		ruleMu.Lock()
		panelRuleSets = map[string]*panelRules{}
		publishRuleTablesLocked()
		ruleMu.Unlock()
		ruleDrops.Store(0)
		wouldRuleDrop.Store(0)
		rulesRejected.Store(0)
		ruleBreakerTrips.Store(0)
	}
	clear()
	t.Cleanup(clear)
}

type rulesKit struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

func newRulesKit(t *testing.T) rulesKit {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return rulesKit{pub, priv}
}

func (k rulesKit) pkg(t *testing.T, b defrules.Bundle) core.PanelDefenseRules {
	t.Helper()
	raw, err := defrules.Encode(b)
	if err != nil {
		t.Fatal(err)
	}
	return core.PanelDefenseRules{Bundle: raw, Signature: defrules.Sign(k.priv, raw), KeyID: defrules.KeyID(k.pub), PublicKey: k.pub}
}

func denyRule(id uint64, prefix string, level uint8) defrules.Rule {
	return defrules.Rule{Op: defrules.Deny, Level: level, Prefix: netip.MustParsePrefix(prefix), TTL: time.Hour, ID: id, Reason: 1}
}

func snap(seq uint64, rules ...defrules.Rule) defrules.Bundle {
	return defrules.Bundle{Kind: defrules.Snapshot, Seq: seq, Issued: rulesT0, Rules: rules}
}

type fakeConn struct {
	net.Conn
	addr   net.Addr
	closed atomic.Bool
	panics bool
}

func (c *fakeConn) RemoteAddr() net.Addr {
	if c.panics {
		panic("boom")
	}
	return c.addr
}
func (c *fakeConn) Close() error { c.closed.Store(true); return nil }

func tcpConn(ip string) *fakeConn {
	return &fakeConn{addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}}
}

func TestRulesPinKeyOnFirstUseAndRejectChanges(t *testing.T) {
	resetRules(t)
	k := newRulesKit(t)
	nc := &NativeCore{}

	// 还没钉住公钥、这次也没带：拒绝
	if _, err := nc.ApplyPanelRules("p1", core.PanelDefenseRules{Bundle: []byte("x")}); !errors.Is(err, errRulesNoKey) {
		t.Fatalf("应 errRulesNoKey：%v", err)
	}
	// 公钥长度不对、key_id 对不上：拒绝且不钉住
	if _, err := nc.ApplyPanelRules("p1", core.PanelDefenseRules{PublicKey: []byte{1, 2, 3}}); err == nil {
		t.Fatal("坏长度的公钥应拒绝")
	}
	for _, keyID := range []string{"deadbeefdeadbeef", ""} {
		if _, err := nc.ApplyPanelRules("p1", core.PanelDefenseRules{PublicKey: k.pub, KeyID: keyID}); !errors.Is(err, errRulesKeyID) {
			t.Fatalf("key_id %q：%v", keyID, err)
		}
	}
	if seq, active := ruleStats("p1"); seq != 0 || active != 0 {
		t.Fatal("拒绝的请求不该留下状态")
	}
	// 只同步公钥：成功，之后只认这把
	if _, err := nc.ApplyPanelRules("p1", core.PanelDefenseRules{PublicKey: k.pub, KeyID: defrules.KeyID(k.pub)}); err != nil {
		t.Fatal(err)
	}
	other := newRulesKit(t)
	if _, err := nc.ApplyPanelRules("p1", other.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))); !errors.Is(err, errRulesKeyChanged) {
		t.Fatalf("换公钥应拒绝：%v", err)
	}
	// 之后不带公钥也行（用钉住的验签）
	pk := k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))
	pk.PublicKey, pk.KeyID = nil, ""
	if res, err := nc.ApplyPanelRules("p1", pk); err != nil || res.Seq != 1 || res.Rules != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	// 不同面板各自钉各自的公钥
	if _, err := nc.ApplyPanelRules("p2", other.pkg(t, snap(1, denyRule(1, "198.51.100.0/24", 4)))); err != nil {
		t.Fatalf("第二个面板用自己的钥匙：%v", err)
	}
	if _, active := ruleStats("p1"); active != 2 {
		t.Fatalf("两个面板的规则合计 2 条：%d", active)
	}
	if rulesRejected.Load() < 2 {
		t.Fatalf("被拒收的包要计数：%d", rulesRejected.Load())
	}
}

func TestRulesRejectBadSignatureAndMalformed(t *testing.T) {
	resetRules(t)
	k := newRulesKit(t)
	nc := &NativeCore{}
	good := k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))
	if _, err := nc.ApplyPanelRules("p", good); err != nil {
		t.Fatal(err)
	}
	before := rulesRejected.Load()

	tampered := good
	tampered.Bundle = append([]byte(nil), good.Bundle...)
	tampered.Bundle[40] ^= 1
	unsigned := k.pkg(t, snap(2, denyRule(2, "203.0.114.0/24", 4)))
	unsigned.Signature = nil
	short := k.pkg(t, snap(3))
	short.Signature = short.Signature[:10]
	// 签对了但内容不合规（正确签名的垃圾）：仍然拒绝
	garbage := []byte("not a bundle at all, but signed properly...........")
	signedGarbage := core.PanelDefenseRules{Bundle: garbage, Signature: defrules.Sign(k.priv, garbage)}
	for name, pk := range map[string]core.PanelDefenseRules{"tampered": tampered, "unsigned": unsigned, "short sig": short, "signed garbage": signedGarbage} {
		if _, err := nc.ApplyPanelRules("p", pk); err == nil {
			t.Errorf("%s 应被拒收", name)
		}
	}
	if got := rulesRejected.Load() - before; got != 4 {
		t.Fatalf("应计 4 次拒收，得 %d", got)
	}
	if seq, active := ruleStats("p"); seq != 1 || active != 1 {
		t.Fatalf("拒收后旧表不变：seq=%d active=%d", seq, active)
	}
	// 重发同一个 seq：不算拒收（面板重发是正常的），旧表不变
	before = rulesRejected.Load()
	if _, err := nc.ApplyPanelRules("p", good); !errors.Is(err, defrules.ErrStale) || rulesRejected.Load() != before {
		t.Fatalf("重发应是 ErrStale 且不计拒收：%v", err)
	}
	// 增量接不上：要快照，计一次拒收
	delta := k.pkg(t, defrules.Bundle{Kind: defrules.Delta, Seq: 9, BaseSeq: 7, Issued: rulesT0, Rules: []defrules.Rule{denyRule(5, "192.0.2.0/24", 4)}})
	if _, err := nc.ApplyPanelRules("p", delta); !errors.Is(err, defrules.ErrNeedSnapshot) {
		t.Fatalf("%v", err)
	}
}

// 断路器（I4）：规则会命中太多近期认证成功的来源，整包拒收。
func TestRulesBreakerProtectsAuthenticatedSources(t *testing.T) {
	resetRules(t)
	withDefense(t, nil, nil)
	k := newRulesKit(t)
	nc := &NativeCore{}
	for i := 0; i < 300; i++ {
		defaultSourceGuard.markGood(netip.AddrFrom4([4]byte{100, 64, byte(i >> 8), byte(i)}).String())
	}
	// 命中 4 个（>0.5%）：拒收，计入拒收与断路器
	if _, err := nc.ApplyPanelRules("p", k.pkg(t, snap(1, denyRule(1, "100.64.0.0/30", 4)))); err == nil {
		t.Fatal("会命中认证成功来源的规则包应被拒收")
	} else {
		var be *defrules.BreakerError
		if !errors.As(err, &be) || be.Hits != 4 || be.Sources != 300 {
			t.Fatalf("应是断路器拒收：%v", err)
		}
		// 错误要带上命中的来源（100.64.0.0–3 之一），node 记日志时截成网段，维护者才知道是哪一段被规则覆盖
		if len(be.Sample) == 0 || !netip.MustParsePrefix("100.64.0.0/30").Contains(be.Sample[0]) {
			t.Fatalf("拒收原因应带命中来源：%+v", be)
		}
	}
	if ruleBreakerTrips.Load() != 1 || rulesRejected.Load() != 1 {
		t.Fatalf("计数：trips=%d rejected=%d", ruleBreakerTrips.Load(), rulesRejected.Load())
	}
	if seq, _ := ruleStats("p"); seq != 0 {
		t.Fatal("被拦下的包不该推进版本")
	}
	// 不碰认证来源的包照常通过
	if _, err := nc.ApplyPanelRules("p", k.pkg(t, snap(2, denyRule(2, "203.0.113.0/24", 4)))); err != nil {
		t.Fatal(err)
	}
	// IPv6 来源以 /64 前缀记录：覆盖它的 /48 规则同样被拦
	defaultSourceGuard.markGood("2001:db8:1:2::77")
	for i := 0; i < 400; i++ { // 来源数够多，单个命中也超 0.5% 才算，这里 1/701 ≈ 0.14% 放行
		defaultSourceGuard.markGood(netip.AddrFrom4([4]byte{100, 65, byte(i >> 8), byte(i)}).String())
	}
	if _, err := nc.ApplyPanelRules("p", k.pkg(t, snap(3, denyRule(3, "2001:db8:1::/48", 4)))); err != nil {
		t.Fatalf("1/701 在 0.5%% 以内应放行：%v", err)
	}
}

func TestDenyBySourceRules(t *testing.T) {
	resetRules(t)
	g := withDefense(t, nil, func(c *DefenseConfig) {
		c.Levels[LevelL4] = DefenseEnforce
		c.Levels[LevelL5] = DefenseEnforce
		c.NeverBlock = []netip.Prefix{netip.MustParsePrefix("198.18.0.0/16")}
	})
	k := newRulesKit(t)
	nc := &NativeCore{}
	apply := func(consumer string, b defrules.Bundle) {
		t.Helper()
		if _, err := nc.ApplyPanelRules(consumer, k.pkg(t, b)); err != nil {
			t.Fatal(err)
		}
	}
	apply("p", snap(1,
		denyRule(1, "203.0.113.0/24", 4), denyRule(2, "2001:db8:1:2::/64", 5),
		denyRule(3, "198.18.0.0/16", 4), denyRule(4, "10.0.0.0/8", 4), denyRule(5, "127.0.0.0/8", 4), denyRule(6, "198.51.100.0/24", 4)))

	// 没有任何规则的面板（空表）与没命中：放行，无计数
	if denyBySourceRules(tcpConn("192.0.2.1")) || ruleDrops.Load() != 0 {
		t.Fatal("没命中不该丢")
	}
	if !denyBySourceRules(tcpConn("203.0.113.9")) || ruleDrops.Load() != 1 {
		t.Fatal("命中 L4 且 enforce 应丢")
	}
	if !denyBySourceRules(tcpConn("2001:db8:1:2:aaaa::1")) {
		t.Fatal("IPv6 /64 规则应覆盖段内地址")
	}
	if denyBySourceRules(tcpConn("2001:db8:1:3::1")) {
		t.Fatal("别的 /64 不该被丢")
	}
	if !denyBySourceRules(tcpConn("::ffff:203.0.113.9")) {
		t.Fatal("v4 映射写法也该命中")
	}
	// never-block：本机、内网、本机配置的网段
	for _, ip := range []string{"198.18.5.5", "10.1.2.3", "127.0.0.1"} {
		if denyBySourceRules(tcpConn(ip)) {
			t.Fatalf("%s 属 never-block，不该丢", ip)
		}
	}
	// 认证成功过的来源永不丢（I1），即使规则覆盖它（规则是在它认证之前下发的）
	g.markGood("198.51.100.77")
	if denyBySourceRules(tcpConn("198.51.100.77")) {
		t.Fatal("认证成功过的来源不能丢")
	}
	if !denyBySourceRules(tcpConn("198.51.100.78")) {
		t.Fatal("同网段没认证过的照丢")
	}

	// 各级独立开关：L4 monitor → 只计数不丢；L5 仍 enforce
	SetDefenseConfig(func() DefenseConfig {
		c := *CurrentDefenseConfig()
		c.Levels[LevelL4] = DefenseMonitor
		return c
	}())
	drops := ruleDrops.Load()
	if denyBySourceRules(tcpConn("203.0.113.9")) || wouldRuleDrop.Load() != 1 || ruleDrops.Load() != drops {
		t.Fatalf("monitor 只计「本来会丢」：would=%d", wouldRuleDrop.Load())
	}
	if !denyBySourceRules(tcpConn("2001:db8:1:2::9")) {
		t.Fatal("L5 仍是 enforce")
	}
	// L4 off：不计数也不丢
	SetDefenseConfig(func() DefenseConfig {
		c := *CurrentDefenseConfig()
		c.Levels[LevelL4] = DefenseOff
		return c
	}())
	would := wouldRuleDrop.Load()
	if denyBySourceRules(tcpConn("203.0.113.9")) || wouldRuleDrop.Load() != would {
		t.Fatal("off 什么都不做")
	}
	// 总开关 off：全部不动
	SetDefenseConfig(func() DefenseConfig {
		c := *CurrentDefenseConfig()
		c.Master = DefenseOff
		return c
	}())
	if denyBySourceRules(tcpConn("2001:db8:1:2::9")) {
		t.Fatal("总开关 off 时 L5 也不丢")
	}
}

func TestDenyBySourceRulesExpiryAndForget(t *testing.T) {
	resetRules(t)
	withDefense(t, nil, func(c *DefenseConfig) { c.Levels[LevelL4] = DefenseEnforce })
	k := newRulesKit(t)
	// 用过去的「收到时刻」应用：规则 1 小时后到期，所以现在已过期（到期用节点本机时钟起算）
	if _, err := applyPanelRules("old", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4))), time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if denyBySourceRules(tcpConn("203.0.113.9")) {
		t.Fatal("过期的规则不该丢")
	}
	// 新的有效，两个面板的规则合并生效；去掉其中一个面板后它的规则立刻失效
	if _, err := applyPanelRules("fresh", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4))), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !denyBySourceRules(tcpConn("203.0.113.9")) {
		t.Fatal("有效规则应丢")
	}
	ForgetPanelRules("fresh")
	if denyBySourceRules(tcpConn("203.0.113.9")) {
		t.Fatal("面板被移除后它的规则不再生效")
	}
	if seq, active := ruleStats("fresh"); seq != 0 || active != 1 {
		t.Fatalf("seq=%d active=%d（old 面板的过期规则仍占一条）", seq, active)
	}
}

func TestDenyBySourceRulesNeverPanics(t *testing.T) {
	resetRules(t)
	g := withDefense(t, nil, func(c *DefenseConfig) { c.Levels[LevelL4] = DefenseEnforce })
	k := newRulesKit(t)
	if _, err := (&NativeCore{}).ApplyPanelRules("p", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))); err != nil {
		t.Fatal(err)
	}
	// 对端地址取不到、不是 TCP、nil 连接：放行；RemoteAddr 自己 panic：兜住放行并计入防御层的 panic 数
	for _, c := range []net.Conn{nil, &fakeConn{}, &fakeConn{addr: &net.UDPAddr{IP: net.ParseIP("203.0.113.9")}}, &fakeConn{addr: &net.TCPAddr{}}} {
		if denyBySourceRules(c) {
			t.Fatalf("取不到 TCP 对端地址时应放行：%#v", c)
		}
	}
	before := g.panics.Load()
	if denyBySourceRules(&fakeConn{panics: true}) {
		t.Fatal("panic 时应放行")
	}
	if g.panics.Load() != before+1 {
		t.Fatal("panic 要计数")
	}
}

// accept 循环：命中的连接立刻关闭、不交给 handle；没命中的照常交给 handle。
func TestAcceptLoopDropsDeniedSources(t *testing.T) {
	resetRules(t)
	withDefense(t, nil, func(c *DefenseConfig) { c.Levels[LevelL4] = DefenseEnforce })
	k := newRulesKit(t)
	if _, err := (&NativeCore{}).ApplyPanelRules("p", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))); err != nil {
		t.Fatal(err)
	}
	bad, good := tcpConn("203.0.113.9"), tcpConn("192.0.2.5")
	queue := []net.Conn{bad, good}
	done := make(chan struct{})
	var handled []net.Conn
	accept := func() (net.Conn, error) {
		if len(queue) == 0 {
			close(done)
			return nil, net.ErrClosed
		}
		c := queue[0]
		queue = queue[1:]
		return c, nil
	}
	runAcceptLoop(done, accept, func(c net.Conn) { handled = append(handled, c) })
	if !bad.closed.Load() {
		t.Fatal("被拒的连接应立即关闭")
	}
	if len(handled) != 1 || handled[0] != net.Conn(good) || good.closed.Load() {
		t.Fatalf("只有没命中的交给 handle：%d", len(handled))
	}
}

func TestStatsCarryRuleState(t *testing.T) {
	resetRules(t)
	g := withDefense(t, nil, nil)
	k := newRulesKit(t)
	if _, err := (&NativeCore{}).ApplyPanelRules("p", k.pkg(t, snap(7, denyRule(1, "203.0.113.0/24", 4), denyRule(2, "198.51.100.0/24", 5)))); err != nil {
		t.Fatal(err)
	}
	ruleDrops.Store(5)
	wouldRuleDrop.Store(6)
	greyApplied.Store(8)
	wouldGrey.Store(9)
	t.Cleanup(func() { greyApplied.Store(0); wouldGrey.Store(0) })
	rulesRejected.Store(3)
	ruleBreakerTrips.Store(2)
	st := g.stats("p")
	if st.AppliedRulesSeq != 7 || st.RulesActive != 2 || st.RuleDrops != 5 || st.WouldRuleDrop != 6 || st.RulesRejected != 3 || st.BreakerTrips != 2 || st.GreyApplied != 8 || st.WouldGrey != 9 {
		t.Fatalf("%+v", st)
	}
	if other := g.stats("someone-else"); other.AppliedRulesSeq != 0 || other.RulesActive != 2 {
		t.Fatalf("没收过规则的面板 seq 为 0，有效规则数是合计：%+v", other)
	}
}

func TestParseNeverBlockConfig(t *testing.T) {
	c, err := ParseDefenseConfig([]byte(`{"never_block":["203.0.113.0/24","198.51.100.7","2001:db8::/32","203.0.113.77/24"]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"203.0.113.0/24", "198.51.100.7/32", "2001:db8::/32", "203.0.113.0/24"}
	if len(c.NeverBlock) != len(want) {
		t.Fatalf("%v", c.NeverBlock)
	}
	for i, p := range c.NeverBlock {
		if p.String() != want[i] {
			t.Fatalf("第 %d 条 %s，应为 %s（主机位抹掉、单地址变 /32）", i, p, want[i])
		}
	}
	for _, bad := range []string{`{"never_block":["nope"]}`, `{"never_block":["300.1.1.1/8"]}`, `{"never_block":[1]}`} {
		if _, err := ParseDefenseConfig([]byte(bad)); err == nil {
			t.Errorf("%s 应被拒绝", bad)
		}
	}
	var many = `{"never_block":[`
	for i := 0; i <= 256; i++ {
		if i > 0 {
			many += ","
		}
		many += `"10.0.0.1"`
	}
	if _, err := ParseDefenseConfig([]byte(many + `]}`)); err == nil {
		t.Fatal("超过条数上限应拒绝")
	}
	if c, err := ParseDefenseConfig([]byte(`{}`)); err != nil || len(c.NeverBlock) != 0 {
		t.Fatal("缺省为空")
	}
}

// 各类永不丢弃的地址：规则故意覆盖它们（规则包校验只管前缀宽度，不管地址性质），执行器仍要放行。
func TestNeverBlockedAddressKinds(t *testing.T) {
	resetRules(t)
	withDefense(t, nil, func(c *DefenseConfig) { c.Levels[LevelL4] = DefenseEnforce })
	k := newRulesKit(t)
	if _, err := (&NativeCore{}).ApplyPanelRules("p", k.pkg(t, snap(1,
		denyRule(1, "169.254.0.0/16", 4), denyRule(2, "0.0.0.0/8", 4), denyRule(3, "224.0.0.0/8", 4),
		denyRule(4, "fe80::/16", 4), denyRule(5, "ff00::/16", 4), denyRule(6, "::/16", 4), denyRule(7, "fc00::/16", 4)))); err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"169.254.1.1", "0.0.0.0", "224.0.0.9", "fe80::1", "ff02::1", "::", "::1", "fd00::1"} {
		if denyBySourceRules(tcpConn(ip)) {
			t.Errorf("%s 属 never-block，不该丢", ip)
		}
	}
	// 直接判断：4in6 写法的内网地址同样算内网
	if !neverBlocked(netip.MustParseAddr("::ffff:10.1.2.3"), &DefenseConfig{}) {
		t.Error("4in6 写法的内网地址也该放行")
	}
	cfg := &DefenseConfig{NeverBlock: []netip.Prefix{netip.MustParsePrefix("198.18.0.0/16")}}
	if !neverBlocked(netip.MustParseAddr("::ffff:198.18.1.1"), cfg) {
		t.Error("4in6 写法的地址也要和本机配置的 v4 网段比对")
	}
	if neverBlocked(netip.MustParseAddr("203.0.113.9"), &DefenseConfig{}) {
		t.Error("普通公网地址不是 never-block")
	}
	// 取对端地址：4in6 还原成 v4
	if a, ok := base.RemoteAddr(tcpConn("::ffff:203.0.113.9")); !ok || !a.Is4() || a.String() != "203.0.113.9" {
		t.Errorf("应还原成 v4：%v %v", a, ok)
	}
}

// 断路器只看还有效的认证成功记录：过了有效期的来源不再算「近期认证成功」，也就不再拦规则包。
func TestBreakerIgnoresExpiredGoodSources(t *testing.T) {
	resetRules(t)
	now := time.Now()
	clock := func() time.Time { return now }
	g := withDefense(t, newSourceGuard(clock), nil)
	for i := 0; i < 300; i++ {
		g.markGood(netip.AddrFrom4([4]byte{100, 64, byte(i >> 8), byte(i)}).String())
	}
	if n := len(g.goodSources()); n != 300 {
		t.Fatalf("应有 300 个有效来源：%d", n)
	}
	now = now.Add(sourceGoodTTL + time.Minute)
	if n := len(g.goodSources()); n != 0 {
		t.Fatalf("过期的认证成功记录不该再算：%d", n)
	}
	k := newRulesKit(t)
	if _, err := (&NativeCore{}).ApplyPanelRules("p", k.pkg(t, snap(1, denyRule(1, "100.64.0.0/24", 4)))); err != nil {
		t.Fatalf("来源都过期了，规则包不该被断路器拦：%v", err)
	}
}

// IPv6 来源的认证成功记录以 /64 为键：同一 /64 里别的地址也受保护。
func TestAuthenticatedIPv6SourceCoversItsPrefix(t *testing.T) {
	resetRules(t)
	g := withDefense(t, nil, func(c *DefenseConfig) { c.Levels[LevelL4] = DefenseEnforce })
	k := newRulesKit(t)
	if _, err := (&NativeCore{}).ApplyPanelRules("p", k.pkg(t, snap(1, denyRule(1, "2001:db8:1::/48", 4)))); err != nil {
		t.Fatal(err)
	}
	g.markGood("2001:db8:1:2::77")
	if denyBySourceRules(tcpConn("2001:db8:1:2:abcd::5")) {
		t.Fatal("同一 /64 里认证成功过，该放行")
	}
	if !denyBySourceRules(tcpConn("2001:db8:1:3::5")) {
		t.Fatal("别的 /64 照丢")
	}
}

// 多个面板的规则同时命中同一地址：取级别最高的那条决定处置（L5 monitor 压过 L4 enforce）。
func TestHighestLevelAcrossPanelsWins(t *testing.T) {
	resetRules(t)
	withDefense(t, nil, func(c *DefenseConfig) {
		c.Levels[LevelL4] = DefenseEnforce
		c.Levels[LevelL5] = DefenseMonitor
	})
	k := newRulesKit(t)
	nc := &NativeCore{}
	// 表的遍历顺序取决于 map，反复重建快照，两种先后都要碰到
	for i := 0; i < 40; i++ {
		ForgetPanelRules("a")
		ForgetPanelRules("b")
		if _, err := nc.ApplyPanelRules("a", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))); err != nil {
			t.Fatal(err)
		}
		if _, err := nc.ApplyPanelRules("b", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 5)))); err != nil {
			t.Fatal(err)
		}
		if denyBySourceRules(tcpConn("203.0.113.9")) {
			t.Fatal("L5 是 monitor，应只计数不丢")
		}
	}
}

// 只观察的规则（Reason 最高位）：该级是 enforce 也只记「本来会丢」；同级里别的面板有真处置的规则时听后者。
func TestObserveOnlyRules(t *testing.T) {
	resetRules(t)
	withDefense(t, nil, func(c *DefenseConfig) { c.Levels[LevelL4] = DefenseEnforce })
	k := newRulesKit(t)
	nc := &NativeCore{}
	obs := denyRule(1, "203.0.113.0/24", 4)
	obs.Reason = 3 | defrules.ReasonObserve
	if _, err := nc.ApplyPanelRules("p", k.pkg(t, snap(1, obs, denyRule(2, "198.51.100.0/24", 4)))); err != nil {
		t.Fatal(err)
	}
	if denyBySourceRules(tcpConn("203.0.113.9")) || wouldRuleDrop.Load() != 1 || ruleDrops.Load() != 0 {
		t.Fatalf("只观察的规则不该丢：would=%d drops=%d", wouldRuleDrop.Load(), ruleDrops.Load())
	}
	if !denyBySourceRules(tcpConn("198.51.100.9")) || ruleDrops.Load() != 1 {
		t.Fatal("同级别里普通规则照常处置")
	}
	// 两个面板同级命中同一来源：真处置的压过只观察的（反复重建以覆盖两种遍历顺序）
	for i := 0; i < 40; i++ {
		ForgetPanelRules("a")
		ForgetPanelRules("b")
		if _, err := nc.ApplyPanelRules("a", k.pkg(t, snap(1, obs))); err != nil {
			t.Fatal(err)
		}
		if _, err := nc.ApplyPanelRules("b", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))); err != nil {
			t.Fatal(err)
		}
		if !denyBySourceRules(tcpConn("203.0.113.9")) {
			t.Fatal("同级时真处置的规则应压过只观察的")
		}
	}
	// 级别不同则高者胜，哪怕高者是只观察
	for i := 0; i < 40; i++ {
		ForgetPanelRules("a")
		ForgetPanelRules("b")
		hi := denyRule(1, "203.0.113.0/24", 5)
		hi.Reason = defrules.ReasonObserve | 1
		SetDefenseConfig(func() DefenseConfig { c := *CurrentDefenseConfig(); c.Levels[LevelL5] = DefenseEnforce; return c }())
		if _, err := nc.ApplyPanelRules("a", k.pkg(t, snap(1, hi))); err != nil {
			t.Fatal(err)
		}
		if _, err := nc.ApplyPanelRules("b", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))); err != nil {
			t.Fatal(err)
		}
		if denyBySourceRules(tcpConn("203.0.113.9")) {
			t.Fatal("L5 只观察压过 L4 真处置：不该丢")
		}
	}
}

// 热路径：没有任何规则时只是一次原子读，不分配；有规则但没命中也不分配。
func TestDenyBySourceRulesAllocations(t *testing.T) {
	resetRules(t)
	withDefense(t, nil, func(c *DefenseConfig) { c.Levels[LevelL4] = DefenseEnforce })
	conn := tcpConn("192.0.2.1")
	if n := testing.AllocsPerRun(1000, func() { denyBySourceRules(conn) }); n != 0 {
		t.Fatalf("没有规则时分配 %v", n)
	}
	k := newRulesKit(t)
	if _, err := (&NativeCore{}).ApplyPanelRules("p", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))); err != nil {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(1000, func() { denyBySourceRules(conn) }); n != 0 {
		t.Fatalf("有规则但没命中时分配 %v", n)
	}
}

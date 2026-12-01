package kernel

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// 计数按入站分开、取走即清零；条目到上限后新组合不计，已有的照常累加，取走后又能计新的。
func TestAuditStoreCapsAndDrains(t *testing.T) {
	var s auditStore
	for i := range maxAuditKeys {
		s.add("a", int64(i+1), 1)
	}
	s.add("a", 1, 1)
	s.add("b", maxAuditKeys+1, 1)
	if s.n != maxAuditKeys || s.byTag["a"][auditKey{uid: 1, id: 1}] != 2 || len(s.byTag["b"]) != 0 || s.dropped != 1 {
		t.Fatalf("上限处理不对：n=%d dropped=%d", s.n, s.dropped)
	}
	got := s.take("a")
	if len(got) != maxAuditKeys || got[0].UserID != 1 || got[0].Hits != 2 || got[1].UserID != 2 {
		t.Fatalf("应按账号排序取出：%d 条，首条 %+v", len(got), got[0])
	}
	if s.n != 0 || s.dropped != 0 || s.take("a") != nil {
		t.Fatal("取走后应清零")
	}
	s.add("b", 5, 9)
	if b := s.take("b"); len(b) != 1 || b[0].AuditID != 9 || b[0].Hits != 1 {
		t.Fatalf("清零后应能计新的：%+v", b)
	}
}

// 审计规则指向出站组时，数据面一次匹配既计审计，又按组成员拨号（不能绕过组直接拿组名去出站集合里找）。
func TestAuditedRuleToGroupDialsMember(t *testing.T) {
	a := newGroupTestProxy(t, "a")
	cfg := groupRouting("fallback", a)
	cfg.Routes = []core.Route{{Matcher: map[string]any{"domain": []any{"site.test"}}, OutboundTag: "g", Audit: 7}}
	rt, err := Build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	var store auditStore
	p := &routedDataPlane{current: rt, tag: "in", audits: &store}
	conn, err := p.DialTCP(context.Background(), route.Meta{UserID: 3, Network: "tcp", Domain: "site.test"}, M.ParseSocksaddrHostPort("site.test", 80))
	if err != nil {
		t.Fatalf("经组拨号失败: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if b, _ := io.ReadAll(conn); string(b) != "a" {
		t.Fatalf("应走到组成员 a，实际 %q", b)
	}
	if got := store.take("in"); len(got) != 1 || got[0].UserID != 3 || got[0].AuditID != 7 || got[0].Hits != 1 {
		t.Fatalf("审计应计一次：%+v", got)
	}
}

// UDP 同理：规则指向出站组时，routedDataPlane.ListenUDP 经 listenTag 按组成员建上游（成员是到本机 sink 的 shadowsocks），
// 带审计的规则计一次，不带的不计。
func TestRuleToGroupListensViaMemberUDP(t *testing.T) {
	for _, audit := range []int64{7, 0} {
		sink, firstSource := udpSourceSink(t)
		cfg := &core.Routing{Outbounds: []core.Outbound{
			{Tag: "up", Type: "shadowsocks", Settings: map[string]any{"server": "127.0.0.1",
				"server_port": sink.LocalAddr().(*net.UDPAddr).Port, "method": "aes-128-gcm", "password": "test-password"}},
			{Tag: "g", Type: GroupType, Settings: map[string]any{"members": []any{"up"}, "strategy": "fallback"}},
		}, Routes: []core.Route{{Matcher: map[string]any{"network": []any{"udp"}}, OutboundTag: "g", Audit: audit}}}
		rt, err := Build(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var store auditStore
		p := &routedDataPlane{current: rt, tag: "in", audits: &store}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		dest := M.ParseSocksaddrHostPort("198.51.100.53", 53)
		pc, err := p.ListenUDP(ctx, route.Meta{UserID: 3, Network: "udp"}, dest)
		if err != nil {
			t.Fatalf("audit=%d：经组建 UDP 上游失败: %v", audit, err)
		}
		if _, err := pc.WriteTo([]byte("ping"), dest.UDPAddr()); err != nil {
			t.Fatal(err)
		}
		if got := firstSource(); got != "127.0.0.1" {
			t.Fatalf("audit=%d：组成员的上游应收到包，来源 %s", audit, got)
		}
		got := store.take("in")
		if audit > 0 && (len(got) != 1 || got[0].UserID != 3 || got[0].AuditID != audit || got[0].Hits != 1) {
			t.Fatalf("audit=%d：审计应计一次：%+v", audit, got)
		}
		if audit == 0 && len(got) != 0 {
			t.Fatalf("不带审计的规则不该计数：%+v", got)
		}
		_ = pc.Close()
		cancel()
		_ = rt.Close()
	}
}

// 审计规则带 IP 类条件时，域名目标按分流解析出的地址命中并计数（与选出站同一次匹配、同一次解析）；目标本身是 IP
// 的走 MatchAudit 快路径，同样计数，带 zone 的 IPv6（::1%lo）去 zone 再比。只比域名字符串的话，域名目标永远计不到这条审计。拨号只连 Use 见
// TestTCPDialUsesRoutedAddrs 带审计的两格。
func TestAuditedIPRuleCountsDomainTarget(t *testing.T) {
	lookups := useRuleResolver(t, outbound.SystemResolver())
	rt, err := Build(&core.Routing{Routes: []core.Route{{Matcher: map[string]any{"ip_cidr": loopbackCIDRs}, OutboundTag: BlockTag, Audit: 9}}})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	var store auditStore
	p := &routedDataPlane{current: rt, tag: "in", audits: &store}
	for _, dest := range []M.Socksaddr{{Fqdn: "localhost", Port: 80}, M.ParseSocksaddrHostPort("127.0.0.1", 80), M.ParseSocksaddrHostPort("::1%lo", 80)} {
		if conn, err := p.DialTCP(context.Background(), route.Meta{UserID: 4, Network: "tcp", Domain: dest.Fqdn, IP: dest.Addr, Port: 80}, dest); err == nil {
			_ = conn.Close()
			t.Fatalf("%s：应被 IP 段规则拦下", dest)
		}
		if got := store.take("in"); len(got) != 1 || got[0].UserID != 4 || got[0].AuditID != 9 || got[0].Hits != 1 {
			t.Fatalf("%s：审计应计一次：%+v", dest, got)
		}
	}
	if n := lookups.asked("localhost"); n != 1 {
		t.Fatalf("localhost 应只解析一次，实际 %d 次", n)
	}
}

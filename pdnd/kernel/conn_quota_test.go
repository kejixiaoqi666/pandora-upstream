package kernel

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

func TestConnQuotaTable(t *testing.T) {
	var q connQuota
	if rel, ok := q.acquire(7); !ok || rel != nil {
		t.Fatal("没配上限时应直接放行、无须归还")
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
	if rel, ok := q.acquire(8); !ok || rel != nil {
		t.Fatal("不限的用户不占名额")
	}
	r1()
	r1() // 重复归还只算一次
	if _, ok := q.acquire(7); !ok {
		t.Fatal("还了一条后应能再开一条")
	}
	if _, ok := q.acquire(7); ok {
		t.Fatal("重复归还不能多出名额")
	}
	q.setUsers([]core.User{{ID: 7}})
	if rel, ok := q.acquire(7); !ok || rel != nil {
		t.Fatal("上限改成 0 后应不限")
	}
	if q.limited.Load() != 0 {
		t.Fatalf("limited = %d，应 0", q.limited.Load())
	}
	r2()
}

func quotaPlane(t *testing.T, limit int, routes ...core.Route) *routedDataPlane {
	t.Helper()
	p := sniffPlane(t, routes...)
	p.quota = &connQuota{}
	p.quota.setUsers([]core.User{{ID: 42, ConnLimit: limit}})
	return p
}

// TCP：满了拒、关了还、拨号失败当场还。
func TestConnQuotaPlaneTCP(t *testing.T) {
	target := newSniffTarget(t, "")
	meta, dest := target.meta()
	meta.UserID = 42
	p := quotaPlane(t, 1)
	ctx := context.Background()

	c1, err := p.DialTCP(ctx, meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DialTCP(ctx, meta, dest); !errors.Is(err, errConnLimit) {
		t.Fatalf("第二条应因上限被拒，err = %v", err)
	}
	other := meta
	other.UserID = 43
	c3, err := p.DialTCP(ctx, other, dest)
	if err != nil {
		t.Fatalf("别的用户不受影响：%v", err)
	}
	_ = c3.Close()
	_ = c1.Close()

	// 拨号失败（目标端口没人听）要当场还名额。
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	deadAddr := ln.Addr().(*net.TCPAddr).AddrPort()
	_ = ln.Close()
	dead := meta
	dead.IP, dead.Port = deadAddr.Addr(), deadAddr.Port()
	if _, err := p.DialTCP(ctx, dead, M.SocksaddrFromNetIP(deadAddr)); err == nil {
		t.Fatal("连已关的端口应失败")
	}
	c4, err := p.DialTCP(ctx, meta, dest)
	if err != nil {
		t.Fatalf("前面的连接关了、失败的也还了，应能再开：%v", err)
	}
	_ = c4.Close()
}

// 嗅探路径：没拨号就关、拨号后再关，都要还名额。
func TestConnQuotaPlaneSniff(t *testing.T) {
	target := newSniffTarget(t, "")
	meta, dest := target.meta()
	meta.UserID = 42
	p := quotaPlane(t, 1, core.Route{Matcher: map[string]any{"domain_suffix": "blocked.test"}, OutboundTag: BlockTag})
	ctx := context.Background()

	c1, err := p.DialTCP(ctx, meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c1.(*sniffConn); !ok {
		t.Fatalf("应走嗅探连接，得到 %T", c1)
	}
	if _, err := p.DialTCP(ctx, meta, dest); !errors.Is(err, errConnLimit) {
		t.Fatalf("嗅探中的连接也占名额，err = %v", err)
	}
	_ = c1.Close()

	c2, err := p.DialTCP(ctx, meta, dest)
	if err != nil {
		t.Fatalf("没拨号就关的嗅探连接应还名额：%v", err)
	}
	if _, err := c2.Write([]byte("GET / HTTP/1.1\r\nHost: ok.test\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if _, err := c2.Read(buf); err != nil {
		t.Fatal(err)
	}
	_ = c2.Close()
	c3, err := p.DialTCP(ctx, meta, dest)
	if err != nil {
		t.Fatalf("拨号成功后关掉的嗅探连接应还名额：%v", err)
	}
	_ = c3.Close()
}

// UDP 会话同样算一条。
func TestConnQuotaPlaneUDP(t *testing.T) {
	allowLoopbackTargets(t)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ap := pc.LocalAddr().(*net.UDPAddr).AddrPort()
	p := quotaPlane(t, 1)
	tcpMeta := route.Meta{IP: ap.Addr(), Port: ap.Port(), Network: "udp", SourceIP: netip.MustParseAddr("203.0.113.9"), UserID: 42}
	dest := M.SocksaddrFromNetIP(ap)
	ctx := context.Background()

	u1, err := p.ListenUDP(ctx, tcpMeta, dest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DialTCP(ctx, tcpMeta, dest); !errors.Is(err, errConnLimit) {
		t.Fatalf("UDP 会话与 TCP 连接合计，err = %v", err)
	}
	_ = u1.Close()
	u2, err := p.ListenUDP(ctx, tcpMeta, dest)
	if err != nil {
		t.Fatalf("UDP 会话关了应还名额：%v", err)
	}
	_ = u2.Close()
}

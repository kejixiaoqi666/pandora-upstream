package handoff

import (
	"net"
	"net/netip"
	"os"
	"testing"
)

func TestQUICRoamAcrossHandoff(t *testing.T) {
	old, hop := newPacket(nil, nil, nil), newPacket(nil, nil, nil)
	GroupPacketFlows([]net.PacketConn{old, hop})
	convert := func(b []byte) []byte { return b }
	g := QUICIDs(old, convert)
	first, err := g.GenerateConnectionID()
	check(t, err)
	other := QUICIDs(newPacket(nil, nil, nil), convert)
	fresh, err := other.GenerateConnectionID()
	check(t, err)
	addr := netip.MustParseAddrPort("192.0.2.1:1234")
	port := netip.MustParseAddrPort("192.0.2.1:5678")
	ip := netip.MustParseAddrPort("192.0.2.2:1234")
	short := append([]byte{0x40}, first...)
	foreign := append([]byte{0x40}, fresh...)
	old.route(addr, short)
	old.route(addr, foreign) // 来包不能登记 CID
	out := new(os.File)
	old.forward(out)
	hop.forward(out)
	rotated, err := g.GenerateConnectionID()
	check(t, err)
	long := append([]byte{0xe0, 0, 0, 0, 1, byte(len(first))}, first...)
	for _, p := range []*packet{old, hop} {
		for _, a := range []netip.AddrPort{addr, port, ip} {
			for _, b := range [][]byte{short, long, append([]byte{0x40}, rotated...)} {
				if p.route(a, b) != nil {
					t.Fatalf("旧连接被转发: %v", a)
				}
			}
			for _, b := range [][]byte{foreign, append([]byte{0xc0, 0, 0, 0, 1, 16}, fresh...), short[:16], long[:21], nil} {
				if p.route(a, b) != out {
					t.Fatalf("新连接或无归属包被截留: %v", a)
				}
			}
		}
	}
	if old.flows.seen != nil {
		t.Fatal("QUIC 不应按来源建表")
	}
	ss := newPacket(nil, nil, nil)
	ss.route(addr, short)
	ss.forward(out)
	if ss.route(ip, short) != out || ss.route(addr, foreign) != nil {
		t.Fatal("普通 UDP 不应解释 CID")
	}
}

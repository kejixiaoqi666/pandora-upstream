package service

import (
	"context"
	"crypto/sha256"
	"net/netip"
	"testing"

	"github.com/google/uuid"
)

func TestDeviceKey(t *testing.T) {
	for in, want := range map[string]string{
		"1.2.3.4":              "1.2.3.4",
		"::ffff:1.2.3.4":       "1.2.3.4",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"fe80::1%eth0":         "fe80::/64",
	} {
		if got := DeviceKey(netip.MustParseAddr(in)); got != want {
			t.Errorf("DeviceKey(%s) = %s，期望 %s", in, got, want)
		}
	}
}

func TestAliveRowsDedupAndOrder(t *testing.T) {
	n1, n2 := tid(1), tid(2)
	sub := tid(50)
	rows := classifyAliveRows(context.Background(), []OnlineEntry{
		{NodeID: n2, UID: 7, IPs: []netip.Addr{netip.MustParseAddr("1.2.3.4")}},
		{NodeID: n1, UID: 7, IPs: []netip.Addr{
			netip.MustParseAddr("1.2.3.4"), netip.MustParseAddr("1.2.3.4"),
			netip.MustParseAddr("2001:db8:1:2::1"), netip.MustParseAddr("2001:db8:1:2::2"), {},
		}},
		{NodeID: n1, UID: 8, IPs: []netip.Addr{netip.MustParseAddr("5.6.7.8")}}, // 找不到订阅
	}, map[int64]uuid.UUID{7: sub}, func(b []byte) []byte { h := sha256.Sum256(b); return h[:] }, nil)
	if len(rows) != 3 || rows[0].NodeID != n1 || rows[1].NodeID != n1 || rows[2].NodeID != n2 {
		t.Fatalf("行 %v", rows)
	}
	if rows[0].IPHash >= rows[1].IPHash || len(rows[0].IPHash) != 64 {
		t.Fatalf("同节点同订阅应按哈希升序：%v", rows)
	}
}

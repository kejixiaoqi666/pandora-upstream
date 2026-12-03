package kernel

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestRealitySIDLog(t *testing.T) {
	var lines []string
	l := newSNILogger("", "reality")
	l.emit = func(_, _, remote, value string) { lines = append(lines, remote+" "+value) }
	now := time.Unix(1_800_000_000, 0)
	l.now = func() time.Time { return now }
	old := realitySIDLog
	realitySIDLog = l
	defer func() { realitySIDLog = old }()

	local := &net.TCPAddr{IP: net.IPv4zero, Port: 443}
	remote := &net.TCPAddr{IP: net.IPv4(203, 0, 113, 9), Port: 50000}
	sid := [8]byte{0xab, 0x12, 0xcd, 0x34, 0, 0xc0, 0xff, 0xee}
	observeRealityShortID(local, remote, "g.example.test", sid)
	observeRealityShortID(local, &net.TCPAddr{IP: net.IPv4(203, 0, 113, 10), Port: 1}, "g.example.test", sid) // 同一 /24、同一 sid：限频
	now = now.Add(2 * time.Minute)
	observeRealityShortID(local, remote, "g.example.test", sid)
	observeRealityShortID(nil, nil, "", sid) // 不 panic
	if len(lines) != 3 {
		t.Fatalf("应记 3 条：%q", lines)
	}
	if !strings.Contains(lines[0], "203.0.113.0/24") || !strings.HasSuffix(lines[0], "0.0.0.0:443|g.example.test|ab12cd3400c0ffee") {
		t.Fatalf("来源截断与 short_id：%q", lines[0])
	}
}

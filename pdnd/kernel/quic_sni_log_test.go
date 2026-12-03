package kernel

import (
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

type sniTestConn struct {
	net.Conn
	remote net.Addr
}

func (c sniTestConn) RemoteAddr() net.Addr { return c.remote }

func TestSNILoggerMasksAndRateLimits(t *testing.T) {
	l := newSNILogger("in-1", "hysteria2")
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	var lines []string
	l.emit = func(tag, protocol, remote, sni string) {
		lines = append(lines, tag+" "+protocol+" "+remote+" "+sni)
	}
	hello := func(ip, sni string) *tls.ClientHelloInfo {
		return &tls.ClientHelloInfo{ServerName: sni, Conn: sniTestConn{remote: &net.UDPAddr{IP: net.ParseIP(ip), Port: 40000}}}
	}

	if !l.observe(hello("203.0.113.9", "Edge-ABCD2345.example.test")) {
		t.Fatal("首次握手应记")
	}
	if l.observe(hello("203.0.113.77", "edge-abcd2345.example.test")) {
		t.Fatal("同网段同 SNI 一分钟内不该重复记")
	}
	if !l.observe(hello("203.0.113.9", "other.example.test")) {
		t.Fatal("不同 SNI 应另记")
	}
	if !l.observe(&tls.ClientHelloInfo{}) {
		t.Fatal("没有 SNI 也记一条（写成 -）")
	}
	now = now.Add(sniLogWindow)
	if !l.observe(hello("203.0.113.9", "edge-abcd2345.example.test")) {
		t.Fatal("过了窗口应再记")
	}
	if len(lines) != 4 {
		t.Fatalf("应 4 条：%v", lines)
	}
	if strings.Contains(strings.Join(lines, "\n"), "203.0.113.9") {
		t.Fatalf("日志不能有完整来源 IP：%v", lines)
	}
	if !strings.Contains(lines[0], "edge-abcd2345.example.test") || !strings.HasPrefix(lines[0], "in-1 hysteria2 ") {
		t.Fatalf("SNI 应小写原样记下：%v", lines[0])
	}
}

func TestSNILoggerBoundedAndKeepsNext(t *testing.T) {
	l := newSNILogger("in", "tuic")
	l.emit = func(string, string, string, string) {}
	for i := 0; i < sniLogMaxKeys+10; i++ {
		l.observe(&tls.ClientHelloInfo{ServerName: strings.Repeat("a", i%300) + ".x"})
	}
	if len(l.seen) > sniLogMaxKeys {
		t.Fatalf("表应有上限：%d", len(l.seen))
	}

	inner := &tls.Config{}
	called := false
	cfg := withSNILog(&tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		called = true
		return inner, nil
	}}, "in", "tuic")
	got, err := cfg.GetConfigForClient(&tls.ClientHelloInfo{ServerName: "a.example.test"})
	if err != nil || got != inner || !called {
		t.Fatal("已有的 GetConfigForClient 应照常调用")
	}
	plain := withSNILog(&tls.Config{}, "in", "tuic")
	if got, err := plain.GetConfigForClient(&tls.ClientHelloInfo{}); got != nil || err != nil {
		t.Fatal("没有下游时应返回 nil 沿用原配置")
	}
}

// 认证之前对端随意换 SNI：去重挡不住，按来源与总量的预算要挡住，且不随去重表清空重置，下个窗口恢复。
func TestSNILoggerBudgetsIgnoreVaryingSNI(t *testing.T) {
	l := newSNILogger("in", "hysteria2")
	now := time.Unix(1_700_000_000, 0)
	l.now = func() time.Time { return now }
	lines := 0
	l.emit = func(string, string, string, string) { lines++ }
	hello := func(ip string, i int) *tls.ClientHelloInfo {
		return &tls.ClientHelloInfo{ServerName: fmt.Sprintf("x%d.example.test", i), Conn: sniTestConn{remote: &net.UDPAddr{IP: net.ParseIP(ip), Port: 1}}}
	}
	for i := 0; i < 10000; i++ {
		l.observe(hello("203.0.113.9", i))
	}
	if lines != sniLogPerSource {
		t.Fatalf("同一来源换 SNI 一窗口应只记 %d 条，实际 %d", sniLogPerSource, lines)
	}
	lines = 0
	for i := 0; i < 20000; i++ {
		l.observe(hello(fmt.Sprintf("198.%d.%d.1", 18+i/250%2, i%250), i)) // 多个 /24 来源
	}
	if lines+sniLogPerSource != sniLogBudget {
		t.Fatalf("一窗口总量应封顶 %d，实际 %d", sniLogBudget, lines+sniLogPerSource)
	}
	now = now.Add(sniLogWindow)
	if !l.observe(hello("203.0.113.9", -1)) {
		t.Fatal("下个窗口应恢复")
	}
}

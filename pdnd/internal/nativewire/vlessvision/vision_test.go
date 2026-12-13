package vlessvision

import (
	"crypto/tls"
	"net"
	"testing"

	utls "github.com/metacubex/utls"

	"github.com/aegispanel/nodeagent/internal/reality"
)

// 三种 TLS 实现的 Conn 都要能被 Vision 认出并取到 input / rawInput；字段布局变了（升级依赖）时这里先失败。
func TestVisionAcceptsSupportedTLSConns(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	var key [16]byte
	conns := map[string]net.Conn{
		"crypto/tls": tls.Client(a, &tls.Config{ServerName: "x.test"}),
		"reality":    reality.Client(a, &reality.Config{ServerName: "x.test"}),
		"utls":       utls.UClient(a, &utls.Config{ServerName: "x.test"}, utls.HelloChrome_Auto),
	}
	for name, c := range conns {
		vc, err := NewVisionConn(c, c, key, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if vc.input == nil || vc.rawInput == nil || vc.netConn != a {
			t.Fatalf("%s: 内部字段没取到", name)
		}
	}
	if _, err := NewVisionConn(a, a, key, nil); err == nil {
		t.Fatal("裸连接应当被拒绝")
	}
}

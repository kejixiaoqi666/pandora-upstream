package reality

import (
	"net"
	"testing"
)

// Clone 要把 OnClientHello 一并带上，否则被克隆的配置悄悄丢掉观测。
func TestConfigCloneKeepsOnClientHello(t *testing.T) {
	called := false
	c := &Config{OnClientHello: func(net.Addr, []byte) { called = true }}
	cl := c.Clone()
	if cl.OnClientHello == nil {
		t.Fatal("Clone 丢了 OnClientHello")
	}
	cl.OnClientHello(nil, nil)
	if !called {
		t.Fatal("克隆出来的回调不是原回调")
	}
}

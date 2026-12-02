package kernel

import (
	"context"
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/pion/transport/v5/stdnet"
)

func TestFrawRepeatedStartCloseReturnsResources(t *testing.T) {
	baseGoroutines := runtime.NumGoroutine()
	for iteration := 0; iteration < 20; iteration++ {
		network, err := stdnet.NewNet()
		if err != nil {
			t.Fatal(err)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		spec := InboundSpec{Config: core.InboundConfig{Tag: "resource-fixture", Protocol: "fraw", Port: 443}}
		value, err := newFrawAdapter(spec)
		if err != nil {
			t.Fatal(err)
		}
		a := value.(*frawAdapter)
		allow := func(ip net.IP) bool { return ip.IsLoopback() }
		if err := a.startOn(context.Background(), spec, AdapterHooks{DataPlane: flessLivePlane{}}, listener, network, allow, allow); err != nil {
			t.Fatal(err)
		}
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	time.Sleep(100 * time.Millisecond)
	if got := runtime.NumGoroutine(); got > baseGoroutines+12 {
		t.Fatalf("重复启停后goroutine未回落: base=%d got=%d", baseGoroutines, got)
	}
}

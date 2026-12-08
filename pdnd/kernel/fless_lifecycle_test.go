package kernel

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// 单入口测试复用生产的多入口装配，不增加只供测试使用的生产构造函数。
func (a *flessAdapter) startOn(parent context.Context, spec InboundSpec, hooks AdapterHooks, listener net.Listener) error {
	return a.startListeners(parent, spec, hooks, []flessListener{{listener: listener, carrier: flessCarrier(spec)}})
}

func TestFlessMultipleListenersCloseAndRejectIncompleteAssembly(t *testing.T) {
	for iteration := range 21 {
		raw, _, _ := anyTLSRealityRaw(t, "decoy.example.test:443")
		raw["wire_version"], raw["topology"], raw["scope"] = 1, "asymmetric", "01010101010101010101010101010101"
		extra, _, _ := anyTLSRealityRaw(t, "other.example.test:443")
		delete(extra, "security")
		extra["listen"], extra["carrier"] = "127.0.0.2", "ftps"
		raw["additional_listeners"] = []any{extra}
		spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
		var listeners []flessListener
		for range 2 {
			listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(reservePort(t))))
			if err != nil {
				closeFlessListeners(listeners)
				t.Fatal(err)
			}
			listeners = append(listeners, flessListener{listener: listener, carrier: "ftps"})
		}
		value, _ := newFlessAdapter(spec)
		a := value.(*flessAdapter)
		ctx, cancel := context.WithCancel(t.Context())
		assembled := listeners
		if iteration == 0 {
			assembled = listeners[:1]
		}
		err := a.startListeners(ctx, spec, AdapterHooks{DataPlane: flessLivePlane{}}, assembled)
		if (err == nil) != (iteration != 0) {
			cancel()
			closeFlessListeners(listeners)
			_ = a.Close()
			t.Fatalf("第%d次入口装配错误=%v", iteration, err)
		}
		cancel()
		closed := make(chan struct{})
		go func() { _ = a.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Fatal("多入口取消未完成清理")
		}
		for _, endpoint := range assembled {
			conn, err := net.DialTimeout("tcp", endpoint.listener.Addr().String(), time.Second)
			if err == nil {
				_ = conn.Close()
				t.Fatal("关闭或装配失败后入口仍开放")
			}
		}
		closeFlessListeners(listeners)
		if liveSessionsOf(a) != 0 || len(a.OnlineIPs()) != 0 {
			t.Fatal("多入口关闭后会话或设备未清零")
		}
	}
}

func TestFlessAdditionalBindFailureClosesEarlierListener(t *testing.T) {
	raw, _, _ := anyTLSRealityRaw(t, "decoy.example.test:443")
	raw["wire_version"], raw["topology"], raw["scope"] = 1, "asymmetric", "01010101010101010101010101010101"
	extra, _, _ := anyTLSRealityRaw(t, "other.example.test:443")
	delete(extra, "security")
	extra["listen"] = "127.0.0.2"
	raw["additional_listeners"] = []any{extra}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	calls := 0
	listeners, err := openFlessListeners(spec, func(InboundSpec) (net.Listener, error) {
		calls++
		if calls == 1 {
			return first, nil
		}
		return net.Listen("tcp", occupied.Addr().String())
	})
	if err == nil || len(listeners) != 0 || calls != 2 {
		closeFlessListeners(listeners)
		t.Fatalf("附加入口绑定失败结果=%v，监听数=%d", err, len(listeners))
	}
	if conn, err := first.Accept(); !errors.Is(err, net.ErrClosed) {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("失败后第一个入口未回收：%v", err)
	}
	if err := occupied.(*net.TCPListener).SetDeadline(time.Now()); err != nil {
		t.Fatal("被占用的原监听被误关闭：", err)
	}
	if conn, err := occupied.Accept(); err == nil {
		_ = conn.Close()
		t.Fatal("原监听意外接收到连接")
	} else if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatal("绑定失败影响了原监听：", err)
	}
}

func TestFlessParentCancelClosesListener(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	raw, _, _ := anyTLSRealityRaw(t, "decoy.example.test:443")
	raw["wire_version"], raw["carrier"] = 1, "ftps"
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Port: 443, Raw: raw}}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(reservePort(t))))
	if err != nil {
		t.Fatal(err)
	}
	value, err := newFlessAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*flessAdapter)
	defer a.Close()
	// 仅测生命周期，注入回环监听以停在承载握手，不放宽产品REALITY/443校验。
	if err := a.startOn(ctx, spec, AdapterHooks{DataPlane: flessLivePlane{}}, listener); err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var greeting [19]byte
	if _, err := conn.Read(greeting[:]); err != nil {
		t.Fatal(err)
	}
	cancel()
	closed := make(chan struct{})
	go func() { _ = a.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("取消后承载握手没有收尾")
	}
	probe, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
	if err == nil {
		_ = probe.Close()
		t.Fatal("取消后监听仍开放")
	}
	if liveSessionsOf(a) != 0 {
		t.Fatal("关闭后仍有会话")
	}
}

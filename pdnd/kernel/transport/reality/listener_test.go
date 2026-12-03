package reality

import (
	"net"
	"sync"
	"testing"
	"time"
)

// testHost 是不带任何防御的宿主：握手名额无限、不拖延、不回落。
type testHost struct{}

func (testHost) RunAcceptLoop(done <-chan struct{}, accept func() (net.Conn, error), handle func(net.Conn)) {
	for {
		conn, err := accept()
		if err != nil {
			return
		}
		select {
		case <-done:
			_ = conn.Close()
			return
		default:
		}
		handle(conn)
	}
}
func (testHost) AcquireHandshake(net.Addr) (func(), bool)           { return func() {}, true }
func (testHost) Tarpit(net.Addr) (time.Duration, func())            { return 0, nil }
func (testHost) Fallback(net.Addr, net.Conn, net.Conn)              {}
func (testHost) ObserveClientHello(net.Addr, []byte)                {}
func (testHost) ObserveShortID(net.Addr, net.Addr, string, [8]byte) {}
func (testHost) HandshakeTimeout() time.Duration                    { return 10 * time.Second }

// REALITY 握手 worker 有 15 秒截止时间，但 Close 不能等它到点：握手中的原始
// 连接要被 Close 关掉，Accept 立刻返回，静默连接也立刻看到 EOF。
func TestRealityListenerCloseKillsHandshakingConn(t *testing.T) {
	// 伪装目标收下连接但不说话：REALITY 握手一开始就会连它，连不上会立刻
	// 失败，测不到「握手卡住」。
	dest, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	var destConns []net.Conn
	var destMu sync.Mutex
	go func() {
		for {
			c, err := dest.Accept()
			if err != nil {
				return
			}
			destMu.Lock()
			destConns = append(destConns, c)
			destMu.Unlock()
		}
	}()
	defer func() {
		destMu.Lock()
		defer destMu.Unlock()
		for _, c := range destConns {
			_ = c.Close()
		}
	}()
	var key [32]byte
	var shortID [8]byte
	listener, err := Listen("tcp", "127.0.0.1:0", ServerConfig{
		Dest:        dest.Addr().String(),
		ServerNames: map[string]bool{"example.com": true},
		PrivateKey:  key[:],
		ShortIDs:    map[[8]byte]bool{shortID: true},
	}, (&net.Dialer{}).DialContext, testHost{}) // 伪装目标在回环上，缺省拨号器只连公网会立刻拒掉
	if err != nil {
		t.Fatal(err)
	}
	reported := make(chan error, 1)
	listener.SetHandshakeErrorHandler(func(_ net.Addr, err error) { reported <- err })
	silent, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		listener.mu.RLock()
		n := len(listener.handshaking)
		listener.mu.RUnlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("静默连接没有进入握手 worker")
		}
		time.Sleep(5 * time.Millisecond)
	}
	accepted := make(chan error, 1)
	go func() {
		_, err := listener.Accept()
		accepted <- err
	}()
	start := time.Now()
	_ = listener.Close()
	select {
	case err := <-accepted:
		if err == nil {
			t.Fatal("Close 之后 Accept 应返回错误")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close 之后 Accept 被握手中的连接拖住")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close 到 Accept 返回用了 %v", elapsed)
	}
	_ = silent.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := silent.Read(make([]byte, 1)); err == nil {
		t.Fatal("Close 之后静默连接仍可读")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("Close 没有关掉握手中的静默连接")
	}
	select {
	case err := <-reported:
		t.Fatalf("Close 打断的握手不该当作握手失败上报：%v", err)
	default:
	}
}

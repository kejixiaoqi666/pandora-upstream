//go:build profile

package kernel

// 本机 pprof 取样用的回环负载：真 Trojan / VLESS 入站，上游是回声服务。不进默认套件。
//
//	go test -tags profile -run TestProfileLoad -cpuprofile cpu.out -memprofile mem.out ./kernel
//
// 两种场景：bulk（少量长连接灌大流量，看转发热路径）与 churn（大量短连接，看建连与认证）。
// 客户端与服务端在同一进程，看服务端热点时用 pprof 的 -focus 'nodeagent/(kernel|core)'。

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/google/uuid"
	M "github.com/sagernet/sing/common/metadata"
)

const profileSeconds = 6

func startProfileEcho(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

type profileTarget struct {
	name   string
	addr   string
	header []byte // 建连后先发的协议头
	skip   int    // 回包前缀字节数（VLESS 响应头 2 字节）
	tls    bool   // 客户端先握手 TLS（自签证书，不校验）
}

func startProfileTrojan(t *testing.T, echo net.Listener) profileTarget {
	t.Helper()
	return startProfileTrojanTLS(t, echo, false)
}

func startProfileTrojanTLS(t *testing.T, echo net.Listener, withTLS bool) profileTarget {
	t.Helper()
	port := freePort(t)
	adapter := &trojanAdapter{users: make(map[string]trojanUser), active: make(map[net.Conn]struct{})}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "trojan", Listen: "127.0.0.1", Port: port}}
	if withTLS {
		c, k := selfPEMPair(t)
		spec.Config.Raw = map[string]any{"tls": true, "cert_mode": "self", "cert_pem": c, "key_pem": k}
	}
	if err := adapter.Validate(spec); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(echo.Addr().(*net.TCPAddr)).Unwrap()}
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: plane}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	if err := adapter.AddUsers([]core.User{{ID: 42, UUID: "secret"}}); err != nil {
		t.Fatal(err)
	}
	header := []byte(trojanPasswordProof("secret") + "\r\n")
	header = append(header, 1, 1, 127, 0, 0, 1)
	var p [2]byte
	binary.BigEndian.PutUint16(p[:], 443)
	header = append(header, p[:]...)
	header = append(header, '\r', '\n')
	name := "trojan"
	if withTLS {
		name = "trojan+tls"
	}
	return profileTarget{name: name, addr: fmt.Sprintf("127.0.0.1:%d", port), header: header, tls: withTLS}
}

func startProfileVLESS(t *testing.T, echo net.Listener) profileTarget {
	t.Helper()
	port := freePort(t)
	id := uuid.New()
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "vless", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"security": "none"}}}
	value, err := newVLESSAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter := value.(*vlessAdapter)
	if err := adapter.Validate(spec); err != nil {
		t.Fatal(err)
	}
	if err := adapter.AddUsers([]core.User{{ID: 7, UUID: id.String()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(echo.Addr().(*net.TCPAddr)).Unwrap()}
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: plane}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	return profileTarget{name: "vless", addr: fmt.Sprintf("127.0.0.1:%d", port), header: vlessTCPRequestHeader(id), skip: 2}
}

// dial 建一条到入站的客户端连接；tls 为真时先做 TLS 握手（自签证书，测试里不校验）。
func (p profileTarget) dial() (net.Conn, error) {
	c, err := net.Dial("tcp", p.addr)
	if err != nil || !p.tls {
		return c, err
	}
	tc := tls.Client(c, &tls.Config{InsecureSkipVerify: true})
	if err := tc.Handshake(); err != nil {
		_ = c.Close()
		return nil, err
	}
	return tc, nil
}

// bulk：conns 条长连接，每条一个写 goroutine 灌 64KB 块、一个读 goroutine 收回声。
func runProfileBulk(t *testing.T, target profileTarget, conns int) {
	var total atomic.Int64
	deadline := time.Now().Add(profileSeconds * time.Second)
	var wg sync.WaitGroup
	for i := 0; i < conns; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := target.dial()
			if err != nil {
				return
			}
			defer c.Close()
			if _, err := c.Write(target.header); err != nil {
				return
			}
			go func() {
				buf := make([]byte, 64<<10)
				first := true
				for {
					n, err := c.Read(buf)
					if first && n >= target.skip {
						n -= target.skip
						first = false
					}
					total.Add(int64(n))
					if err != nil {
						return
					}
				}
			}()
			block := make([]byte, 64<<10)
			for time.Now().Before(deadline) {
				if _, err := c.Write(block); err != nil {
					return
				}
			}
			if cw, ok := c.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			}
			time.Sleep(200 * time.Millisecond)
		}()
	}
	wg.Wait()
	t.Logf("%s bulk conns=%d: %.0f MB/s（回声往返字节 %d）", target.name, conns, float64(total.Load())/profileSeconds/1e6, total.Load())
}

// churn：workers 个并发，每次建连、发协议头与 1KB、读回声、关。
func runProfileChurn(t *testing.T, target profileTarget, workers int) {
	var done, failed atomic.Int64
	deadline := time.Now().Add(profileSeconds * time.Second)
	var wg sync.WaitGroup
	payload := make([]byte, 1024)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, target.skip+len(payload))
			for time.Now().Before(deadline) {
				c, err := target.dial()
				if err != nil {
					failed.Add(1)
					continue
				}
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				out := append(append([]byte(nil), target.header...), payload...)
				if _, err := c.Write(out); err != nil {
					failed.Add(1)
					_ = c.Close()
					continue
				}
				if _, err := io.ReadFull(c, buf); err != nil {
					failed.Add(1)
				} else {
					done.Add(1)
				}
				_ = c.Close()
			}
		}()
	}
	wg.Wait()
	t.Logf("%s churn workers=%d: %.0f 连接/秒（失败 %d）", target.name, workers, float64(done.Load())/profileSeconds, failed.Load())
}

func TestProfileLoad(t *testing.T) {
	echo := startProfileEcho(t)
	starters := []func(*testing.T, net.Listener) profileTarget{
		startProfileTrojan, startProfileVLESS,
		func(t *testing.T, e net.Listener) profileTarget { return startProfileTrojanTLS(t, e, true) },
	}
	for _, start := range starters {
		target := start(t, echo)
		runProfileBulk(t, target, 4)
		runProfileChurn(t, target, 32)
	}
}

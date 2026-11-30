package kernel

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/transport/reality"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// 面板配置里、认证不过的连接会被转发过去的目标：REALITY 的 dest 只连公网，回落与 ShadowTLS 握手站点
// 只连公网或本机回环。指到内网或回环就等于给所有人开了一条通往节点本机与内网的 TCP 转发。

// REALITY 的 dest 配成回环：认证不过的连接不被转过去，dest 一个连接都收不到；
// 对照组放开拨号检查，同样的配置能连到，证明测试本身看得见拨号。
func TestRealityDestDialsOnlyPublic(t *testing.T) {
	t.Cleanup(func() { reality.DestDialControl = nil }) // TestMain 给整个包放开了
	for _, control := range []func(context.Context, string, string, syscall.RawConn) error{core.PublicDialControl, nil} {
		reality.DestDialControl = control
		dest, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer dest.Close()
		accepted := make(chan struct{}, 1)
		go func() {
			if conn, err := dest.Accept(); err == nil {
				accepted <- struct{}{}
				_ = conn.Close()
			}
		}()
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		listener, err := ListenReality("tcp", "127.0.0.1:0", RealityServerConfig{Dest: dest.Addr().String(),
			ServerNames: map[string]bool{"example.com": true}, PrivateKey: key.Bytes(), ShortIDs: map[[8]byte]bool{{1}: true}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go func() { _, _ = listener.Accept() }()
		raw, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		probe := tls.Client(raw, &tls.Config{ServerName: "example.com", InsecureSkipVerify: true}) //nolint:gosec // 只是一个不懂 REALITY 的探测者
		_ = probe.SetDeadline(time.Now().Add(time.Second))
		go func() { _ = probe.Handshake() }()
		select {
		case <-accepted:
			if control != nil {
				t.Fatal("REALITY 把认证不过的连接转到了回环上的 dest")
			}
		case <-time.After(500 * time.Millisecond):
			if control == nil {
				t.Fatal("对照组 dest 没收到连接，测试看不见拨号")
			}
		}
	}
}

// 回落目标只连公网或本机回环：内网地址在建连之前就被拒。
func TestProbeFallbackDialsOnlyPublicOrLoopback(t *testing.T) {
	local, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	conn, err := dialProbeFallback(t.Context(), local.Addr().String())
	if err != nil {
		t.Fatalf("本机回环的回落目标被拒：%v", err)
	}
	_ = conn.Close()
	for _, target := range []string{"10.0.0.1:80", "192.168.1.1:80", "169.254.169.254:80", "[fd00::1]:80", "100.64.0.1:80"} {
		if _, err := dialProbeFallback(t.Context(), target); !errors.Is(err, core.ErrNonPublicTarget) {
			t.Errorf("回落目标 %s 应在建连前被拒：%v", target, err)
		}
	}
}

type refusingRecordPlane struct{ testPlaneRecorder }

func (p *refusingRecordPlane) DialTCP(_ context.Context, _ route.Meta, destination M.Socksaddr) (net.Conn, error) {
	p.recordDial(destination)
	return nil, net.ErrClosed
}
func (p *refusingRecordPlane) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	return nil, net.ErrClosed
}

// ShadowTLS 的握手站点只连公网或本机回环；域名先解析、核对，再按核对过的 IP 交给数据面拨。
func TestShadowTLSHandshakeDialsOnlyPublicOrLoopback(t *testing.T) {
	plane := &refusingRecordPlane{}
	dialer := shadowTLSDialer{adapter: &shadowTLSAdapter{plane: plane}}
	for _, target := range []string{"10.0.0.1:443", "192.168.1.1:443", "[fd00::1]:443"} {
		if _, err := dialer.DialContext(t.Context(), "tcp", M.ParseSocksaddr(target)); !errors.Is(err, core.ErrNonPublicTarget) {
			t.Errorf("握手站点 %s 应被拒：%v", target, err)
		}
	}
	if dialed := plane.DialedTargets(); len(dialed) != 0 {
		t.Fatalf("被拒的目标交给了数据面：%v", dialed)
	}
	_, _ = dialer.DialContext(t.Context(), "tcp", M.ParseSocksaddr("localhost:443"))
	if dialed := plane.DialedTargets(); len(dialed) == 0 || !dialed[0].Addr.IsLoopback() || dialed[0].Fqdn != "" {
		t.Fatalf("回环域名应解析成 IP 再交给数据面：%v", dialed)
	}
}

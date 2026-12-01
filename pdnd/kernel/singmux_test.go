package kernel

// sing-mux 多路复用的互通：用 sing-mux 自己的客户端（sing-box 的 multiplex、mihomo 的 smux
// 同一份实现）经 VLESS / VMess / Trojan / Shadowsocks / Shadowsocks 2022 连真实 NativeCore，
// smux / yamux / h2mux 带与不带填充都要能跑 TCP 与两种 UDP，所有子流只占一条外层连接，
// 流量记到用户上；用户被移出名单时复用里的子流跟着断。用户与口令全是虚构的。

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	mux "github.com/sagernet/sing-mux"
	ss2022ref "github.com/sagernet/sing-shadowsocks/shadowaead_2022"
	SS "github.com/sagernet/sing-shadowsocks2"
	vmessref "github.com/sagernet/sing-vmess"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
)

type singMuxTestProto struct {
	name, proto, uuid string
	raw               map[string]any
	// dial 建一条经代理到 destination（复用地址是域名）的连接。
	dial func(port int, user core.User, destination M.Socksaddr) (net.Conn, error)
}

func singMuxTestProtos() []singMuxTestProto {
	return []singMuxTestProto{
		{name: "vless", proto: "vless", uuid: "5c0e5a43-9d55-4f5e-a3c7-1a0de0f1b301", raw: map[string]any{"network": "tcp"}, dial: dialSingMuxVLESS},
		{name: "vmess", proto: "vmess", uuid: "5c0e5a43-9d55-4f5e-a3c7-1a0de0f1b302", raw: map[string]any{"security": "aes-128-gcm"},
			dial: func(port int, user core.User, destination M.Socksaddr) (net.Conn, error) {
				raw, err := dialSingMuxRaw(port)
				if err != nil {
					return nil, err
				}
				client, err := vmessref.NewClient(user.UUID, "aes-128-gcm", 0)
				if err != nil {
					_ = raw.Close()
					return nil, err
				}
				return client.DialConn(raw, destination)
			}},
		{name: "trojan", proto: "trojan", uuid: "sing-mux-trojan", dial: dialSingMuxTrojan},
		{name: "shadowsocks", proto: "shadowsocks", uuid: "sing-mux-ss", raw: map[string]any{"method": "aes-128-gcm"},
			dial: func(port int, user core.User, destination M.Socksaddr) (net.Conn, error) {
				raw, err := dialSingMuxRaw(port)
				if err != nil {
					return nil, err
				}
				method, err := SS.CreateMethod(context.Background(), "aes-128-gcm", SS.MethodOptions{Password: user.UUID})
				if err != nil {
					_ = raw.Close()
					return nil, err
				}
				return method.DialEarlyConn(raw, destination), nil
			}},
		{name: "shadowsocks2022", proto: "shadowsocks", uuid: "sing-mux-ss2022",
			raw: map[string]any{"method": "2022-blake3-aes-128-gcm", "password": base64.StdEncoding.EncodeToString(ss2022TestIPSK(16))},
			dial: func(port int, user core.User, destination M.Socksaddr) (net.Conn, error) {
				raw, err := dialSingMuxRaw(port)
				if err != nil {
					return nil, err
				}
				method, err := ss2022ref.New("2022-blake3-aes-128-gcm", [][]byte{ss2022TestIPSK(16), ss2022UserPSK(user.UUID, 16)}, nil)
				if err != nil {
					_ = raw.Close()
					return nil, err
				}
				return method.DialConn(raw, destination)
			}},
	}
}

func dialSingMuxRaw(port int) (net.Conn, error) {
	return net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), 3*time.Second)
}

// dialSingMuxVLESS 发 VLESS TCP 请求，目标按域名写（地址类型 2）。
func dialSingMuxVLESS(port int, user core.User, destination M.Socksaddr) (net.Conn, error) {
	conn, err := dialSingMuxRaw(port)
	if err != nil {
		return nil, err
	}
	id := uuid.MustParse(user.UUID)
	header := []byte{vlessVersion}
	header = append(header, id[:]...)
	header = append(header, 0, vlessTCP, byte(destination.Port>>8), byte(destination.Port), 2, byte(len(destination.Fqdn)))
	header = append(header, destination.Fqdn...)
	if _, err := conn.Write(header); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var response [2]byte
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conn, response[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Time{})
	return conn, nil
}

// dialSingMuxTrojan 发 Trojan CONNECT，目标按域名写（地址类型 3）。
func dialSingMuxTrojan(port int, user core.User, destination M.Socksaddr) (net.Conn, error) {
	conn, err := dialSingMuxRaw(port)
	if err != nil {
		return nil, err
	}
	header := []byte(trojanPasswordProof(user.UUID) + "\r\n")
	header = append(header, 1, 3, byte(len(destination.Fqdn)))
	header = append(header, destination.Fqdn...)
	header = append(header, byte(destination.Port>>8), byte(destination.Port), '\r', '\n')
	if _, err := conn.Write(header); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// singMuxTestDialer 是复用客户端的底层拨号器，数一共建了几条外层连接。
type singMuxTestDialer struct {
	dial  func(destination M.Socksaddr) (net.Conn, error)
	dials atomic.Int32
}

func (d *singMuxTestDialer) DialContext(_ context.Context, _ string, destination M.Socksaddr) (net.Conn, error) {
	d.dials.Add(1)
	return d.dial(destination)
}

func (d *singMuxTestDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("复用客户端不该直接开 UDP")
}

func TestSingMuxServesProxyProtocols(t *testing.T) {
	for _, p := range singMuxTestProtos() {
		t.Run(p.name, func(t *testing.T) {
			echo := startLifecycleEcho(t, false)
			udpEcho := startUDPWiringEcho(t)
			user := core.User{ID: 7300, UUID: p.uuid}
			c, port, tag := startLifecycleCore(t, lifecycleProto{name: p.proto, raw: p.raw}, []core.User{user})
			for _, protocol := range []string{"smux", "yamux", "h2mux"} {
				for _, padding := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/padding=%v", protocol, padding), func(t *testing.T) {
						runSingMuxRound(t, p, port, user, protocol, padding, echo.addr(), udpEcho)
					})
				}
			}
			// 每轮 3 条 TCP 各回显 15 字节以上、两种 UDP 各至少一包，共 6 轮。
			enough := func(sum []core.UserTraffic) bool {
				for _, tr := range sum {
					if tr.ID == user.ID {
						return tr.Upload >= 6*3*15 && tr.Download >= 6*3*15
					}
				}
				return false
			}
			traffic := waitTraffic(t, func() ([]core.UserTraffic, error) { return c.GetTraffic(tag) }, enough)
			var got core.UserTraffic
			for _, tr := range traffic {
				if tr.ID == user.ID {
					got = tr
				}
			}
			if got.Upload < 6*3*15 || got.Download < 6*3*15 {
				t.Fatalf("复用里的流量没记到用户上：%+v", got)
			}
		})
	}
}

func runSingMuxRound(t *testing.T, p singMuxTestProto, port int, user core.User, protocol string, padding bool, echo *net.TCPAddr, udpEcho *udpWiringEcho) {
	dialer := &singMuxTestDialer{dial: func(destination M.Socksaddr) (net.Conn, error) { return p.dial(port, user, destination) }}
	client, err := mux.NewClient(mux.Options{Dialer: dialer, Protocol: protocol, MaxConnections: 1, Padding: padding})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 三条 TCP 子流并发回显。
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			conn, err := client.DialContext(ctx, "tcp", M.SocksaddrFromNet(echo))
			if err != nil {
				errs <- fmt.Errorf("开第 %d 条 TCP 子流：%w", i, err)
				return
			}
			defer conn.Close()
			if err := echoOnce(conn, fmt.Sprintf("sing-mux-tcp-%s-%v-%d", protocol, padding, i)); err != nil {
				errs <- fmt.Errorf("第 %d 条 TCP 子流回显：%w", i, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// UDP：固定目标（sing-box 的普通 UDP）与按包带地址（UDP over 复用的 packet addr）。
	connected, err := client.DialContext(ctx, "udp", M.SocksaddrFromNet(udpEcho.addr()))
	if err != nil {
		t.Fatalf("开 UDP 子流：%v", err)
	}
	defer connected.Close()
	connectedPC, ok := connected.(net.PacketConn)
	if !ok {
		t.Fatalf("UDP 子流 %T 不是 PacketConn", connected)
	}
	if err := deviceWiringUDPEcho(connectedPC, udpEcho.addr(), udpEcho.nextPayload()); err != nil {
		t.Fatalf("固定目标 UDP 回显：%v", err)
	}
	addressed, err := client.ListenPacket(ctx, M.SocksaddrFromNet(udpEcho.addr()))
	if err != nil {
		t.Fatalf("开按包带地址的 UDP 子流：%v", err)
	}
	defer addressed.Close()
	if err := deviceWiringUDPEcho(addressed, udpEcho.addr(), udpEcho.nextPayload()); err != nil {
		t.Fatalf("按包带地址 UDP 回显：%v", err)
	}

	if n := dialer.dials.Load(); n != 1 {
		t.Fatalf("所有子流应只占 1 条外层连接，实际建了 %d 条", n)
	}
}

func TestSingMuxRevokedUserDropsStreams(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	user := core.User{ID: 7301, UUID: "5c0e5a43-9d55-4f5e-a3c7-1a0de0f1b3ff"}
	c, port, tag := startLifecycleCore(t, lifecycleProto{name: "vless", raw: map[string]any{"network": "tcp"}}, []core.User{user})
	dialer := &singMuxTestDialer{dial: func(destination M.Socksaddr) (net.Conn, error) { return dialSingMuxVLESS(port, user, destination) }}
	client, err := mux.NewClient(mux.Options{Dialer: dialer, Protocol: "h2mux", MaxConnections: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := client.DialContext(context.Background(), "tcp", M.SocksaddrFromNet(echo.addr()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := echoOnce(conn, "before-revoke"); err != nil {
		t.Fatal(err)
	}
	if live := c.liveSessionsForTest(tag); live != 1 {
		t.Fatalf("一条外层复用连接应登记 1 个会话，实际 %d", live)
	}
	if err := c.DelUsers(tag, []string{user.UUID}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("用户被移出名单后，复用里的子流仍能读")
	} else {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatal("用户被移出名单后，复用里的子流 3 秒内没有断")
		}
	}
	if ok, why := waitFor(3*time.Second, func() (bool, string) {
		live := c.liveSessionsForTest(tag)
		return live == 0, fmt.Sprintf("会话=%d", live)
	}); !ok {
		t.Fatalf("移出名单后复用会话没收尾：%s", why)
	}
}

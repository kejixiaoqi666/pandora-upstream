package kernel

// 在线设备接线的 UDP 路径：UDP 会话同样经 onlineDevices 登记、收尾时撤销。
// 每个协议：同 IP 上一个 UDP 会话加另一条连接（配一条 TCP；无 TCP 时第二条也是 UDP 会话），
// 设备上限 1 时都放行；关掉 UDP 会话后仍在线；全部关掉才离线。漏掉 UDP 路径的 leave
// 会让最后一步永远等不到离线。
//
// 经典 SS 与 SS2022 的 UDP 都按会话转发、空闲才回收，分别见 TestOnlineDevicesWiringSSUDP
// 与 TestOnlineDevicesWiringSS2022UDP。用户与口令全是虚构的。

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	gofrsuuid "github.com/gofrs/uuid/v5"
	hy2 "github.com/sagernet/sing-quic/hysteria2"
	tuic "github.com/sagernet/sing-quic/tuic"
	SS "github.com/sagernet/sing-shadowsocks2"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

type deviceUDPCase struct {
	name, proto, uuid string
	raw               func(t *testing.T) map[string]any
	// openUDP 建一个经代理到回显上游的 UDP 会话并确认打通。
	openUDP func(env deviceWiringEnv, echo *udpWiringEcho) (io.Closer, error)
	// openTCP 为 nil 时第二条连接也是 UDP 会话。
	openTCP func(env deviceWiringEnv) (io.Closer, error)
}

func TestOnlineDevicesWiringUDP(t *testing.T) {
	quicRaw := deviceWiringTLSRaw(map[string]any{"network": "udp"})
	cases := []deviceUDPCase{
		{name: "hysteria2", proto: "hysteria2", uuid: "device-wiring-udp-hy2", raw: quicRaw, openUDP: openDeviceWiringHy2UDP, openTCP: openDeviceWiringHy2},
		{name: "tuic", proto: "tuic", uuid: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7301", raw: quicRaw, openUDP: openDeviceWiringTUICUDP, openTCP: openDeviceWiringTUIC},
		{name: "socks", proto: "socks", uuid: "device-wiring-udp-socks", openUDP: openDeviceWiringSOCKSUDP, openTCP: lifecycleOpen(dialDeviceWiringSOCKS5)},
		{name: "trojan", proto: "trojan", uuid: "device-wiring-udp-trojan", openUDP: openDeviceWiringTrojanUDP, openTCP: lifecycleOpen(dialLifecycleTrojan)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runDeviceWiringUDP(t, tc) })
	}
}

func runDeviceWiringUDP(t *testing.T, tc deviceUDPCase) {
	tcpEcho := startLifecycleEcho(t, false)
	udpEcho := startUDPWiringEcho(t)
	user := core.User{ID: 7200, UUID: tc.uuid, DeviceLimit: 1}
	raw := map[string]any{}
	if tc.raw != nil {
		raw = tc.raw(t)
	}
	c, port, tag := startLifecycleCore(t, lifecycleProto{name: tc.proto, raw: raw}, []core.User{user})
	adapter := deviceWiringAdapter(t, c, tag)
	env := deviceWiringEnv{t: t, port: port, user: user, target: tcpEcho.addr(), adapter: adapter}
	online := func() []string { return adapter.OnlineIPs()[user.ID] }

	udp, err := tc.openUDP(env, udpEcho)
	if err != nil {
		t.Fatalf("UDP 会话：%v", err)
	}
	defer udp.Close()
	if !c.UpgradeBusy() {
		t.Fatal("已有 UDP 会话，升级检查却报告空闲")
	}
	var second io.Closer
	if tc.openTCP != nil {
		second, err = tc.openTCP(env)
	} else {
		second, err = tc.openUDP(env, udpEcho)
	}
	if err != nil {
		t.Fatalf("同 IP 第二条连接被拒（上限 1，同 IP 不该额外占名额）：%v", err)
	}
	defer second.Close()
	if got := online(); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		t.Fatalf("UDP 会话加第二条连接后在线=%v，期望 [127.0.0.1]", got)
	}

	// 关掉 UDP 会话：另一条还在，用户必须仍在线。
	_ = udp.Close()
	time.Sleep(300 * time.Millisecond)
	if got := online(); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		t.Fatalf("关掉 UDP 会话后在线=%v，期望仍是 [127.0.0.1]", got)
	}

	// 全部关掉才离线。
	_ = second.Close()
	if ok, why := waitFor(6*time.Second, func() (bool, string) {
		ips := online()
		return len(ips) == 0, fmt.Sprintf("在线=%v 会话=%d", ips, liveSessionsOf(adapter))
	}); !ok {
		t.Fatalf("全部关掉后仍在线（UDP 路径漏了 leave？）：%s", why)
	}
}

func deviceWiringAdapter(t *testing.T, c *NativeCore, tag string) Adapter {
	t.Helper()
	in, err := c.getInbound(tag)
	if err != nil {
		t.Fatal(err)
	}
	in.mu.RLock()
	defer in.mu.RUnlock()
	return in.adapter
}

// ssUDPSessionCount 是 SS 入站当前的 UDP 会话数。
func ssUDPSessionCount(a *shadowsocksAdapter) int {
	a.udpMu.Lock()
	defer a.udpMu.Unlock()
	return a.udpLive
}

// udpWiringEcho 是 UDP 回显上游。
type udpWiringEcho struct {
	pc  *net.UDPConn
	seq atomic.Int64
}

func startUDPWiringEcho(t *testing.T) *udpWiringEcho {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	e := &udpWiringEcho{pc: pc}
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(buf[:n], addr)
		}
	}()
	t.Cleanup(func() { _ = pc.Close() })
	return e
}

func (e *udpWiringEcho) addr() *net.UDPAddr { return e.pc.LocalAddr().(*net.UDPAddr) }

func (e *udpWiringEcho) nextPayload() string {
	return fmt.Sprintf("device-wiring-udp-%d", e.seq.Add(1))
}

// deviceWiringUDPEcho 经 pc 发一包到 target 并等回显。UDP（尤其 QUIC DATAGRAM）
// 在忙的机器上会丢包：每 300ms 重发一次，最多等 5 秒。
func deviceWiringUDPEcho(pc udpClient, target net.Addr, payload string) error {
	defer func() { _ = pc.SetReadDeadline(time.Time{}) }()
	deadline := time.Now().Add(5 * time.Second)
	buf := make([]byte, 2048)
	var lastErr error
	for time.Now().Before(deadline) {
		if _, err := pc.WriteTo([]byte(payload), target); err != nil {
			return err
		}
		_ = pc.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, _, err := pc.ReadFrom(buf)
		if err == nil {
			if string(buf[:n]) != payload {
				return fmt.Errorf("udp echo=%q", buf[:n])
			}
			return nil
		}
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			return err
		}
		lastErr = err
	}
	return fmt.Errorf("5 秒内没收到 UDP 回显：%v", lastErr)
}

func openDeviceWiringHy2UDP(env deviceWiringEnv, echo *udpWiringEcho) (io.Closer, error) {
	ctx := context.Background()
	client, err := hy2.NewClient(hy2.ClientOptions{
		Context: ctx, Dialer: outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil),
		ServerAddress: M.ParseSocksaddrHostPort("127.0.0.1", uint16(env.port)),
		Password:      env.user.UUID, TLSConfig: deviceWiringQUICClientTLS(),
	})
	if err != nil {
		return nil, err
	}
	closeClient := func() error { return client.CloseWithError(nil) }
	udp, err := client.ListenPacket(ctx)
	if err != nil {
		_ = closeClient()
		return nil, err
	}
	if err := deviceWiringUDPEcho(udp, M.SocksaddrFromNet(echo.addr()), echo.nextPayload()); err != nil {
		_ = udp.Close()
		_ = closeClient()
		return nil, err
	}
	// Hysteria2 的 UDP 会话没有关闭报文，服务端靠 QUIC 连接断开或空闲超时收尾：关整个客户端。
	return streamThenClient(udp, closeClient), nil
}

func openDeviceWiringTUICUDP(env deviceWiringEnv, echo *udpWiringEcho) (io.Closer, error) {
	ctx := context.Background()
	parsed, err := gofrsuuid.FromString(env.user.UUID)
	if err != nil {
		return nil, err
	}
	client, err := tuic.NewClient(tuic.ClientOptions{
		Context: ctx, Dialer: outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil),
		ServerAddress: M.ParseSocksaddrHostPort("127.0.0.1", uint16(env.port)),
		TLSConfig:     deviceWiringQUICClientTLS(), UUID: [16]byte(parsed), Password: env.user.UUID,
	})
	if err != nil {
		return nil, err
	}
	closeClient := func() error { return client.CloseWithError(nil) }
	udp, err := client.ListenPacket(ctx)
	if err != nil {
		_ = closeClient()
		return nil, err
	}
	if err := deviceWiringUDPEcho(udp, M.SocksaddrFromNet(echo.addr()), echo.nextPayload()); err != nil {
		_ = udp.Close()
		_ = closeClient()
		return nil, err
	}
	return streamThenClient(udp, closeClient), nil
}

func openDeviceWiringSOCKSUDP(env deviceWiringEnv, echo *udpWiringEcho) (io.Closer, error) {
	control, reply, err := socks5DeviceWiringRequest(env.port, env.user, 3, net.IPv4zero, 0)
	if err != nil {
		return nil, err
	}
	relay := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(reply[8])<<8 | int(reply[9])}
	udp, err := net.DialUDP("udp4", nil, relay)
	if err != nil {
		_ = control.Close()
		return nil, err
	}
	closeAll := closerFunc(func() error { return errors.Join(udp.Close(), control.Close()) })
	payload := echo.nextPayload()
	buf := make([]byte, 2048)
	var n int
	for try := 0; ; try++ {
		if _, err = udp.Write(socksUDPDatagram(echo.addr(), []byte(payload))); err != nil {
			_ = closeAll.Close()
			return nil, err
		}
		_ = udp.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if n, err = udp.Read(buf); err == nil || try >= 15 {
			break
		}
	}
	if err != nil || n < 10 || string(buf[10:n]) != payload {
		_ = closeAll.Close()
		return nil, fmt.Errorf("socks udp echo=%q err=%v", buf[:n], err)
	}
	_ = udp.SetReadDeadline(time.Time{})
	// 关控制连接即结束这次 UDP ASSOCIATE。
	return closeAll, nil
}

func openDeviceWiringTrojanUDP(env deviceWiringEnv, echo *udpWiringEcho) (io.Closer, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(env.port)), 3*time.Second)
	if err != nil {
		return nil, err
	}
	target := echo.addr()
	header := []byte(trojanPasswordProof(env.user.UUID) + "\r\n")
	header = append(header, trojanCommandUDP, 1)
	header = append(header, target.IP.To4()...)
	header = append(header, byte(target.Port>>8), byte(target.Port), '\r', '\n')
	if _, err := conn.Write(header); err != nil {
		_ = conn.Close()
		return nil, err
	}
	payload := echo.nextPayload()
	destination := vlessDestination{IP: netip.MustParseAddr("127.0.0.1"), Host: "127.0.0.1", Port: uint16(target.Port)}
	if err := writeTrojanUDPPacket(conn, destination, []byte(payload)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, got, err := readTrojanUDPPacket(conn, make([]byte, trojanUDPMaxPacket))
	if err != nil || string(got) != payload {
		_ = conn.Close()
		return nil, fmt.Errorf("trojan udp echo=%q err=%v", got, err)
	}
	_ = conn.SetReadDeadline(time.Time{})
	return conn, nil
}

// hy2 / TUIC 每用户 UDP 会话上限：到上限的新会话被拒，已有会话不受影响；
// 关掉一个才腾出名额。上限在测试里调成 1。
func TestQUICUDPSessionQuotaWiring(t *testing.T) {
	quicRaw := deviceWiringTLSRaw(map[string]any{"network": "udp"})
	for _, tc := range []deviceUDPCase{
		{name: "hysteria2", proto: "hysteria2", uuid: "device-wiring-quota-hy2", raw: quicRaw, openUDP: openDeviceWiringHy2UDP},
		{name: "tuic", proto: "tuic", uuid: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7401", raw: quicRaw, openUDP: openDeviceWiringTUICUDP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			udpEcho := startUDPWiringEcho(t)
			user := core.User{ID: 7300, UUID: tc.uuid}
			c, port, tag := startLifecycleCore(t, lifecycleProto{name: tc.proto, raw: tc.raw(t)}, []core.User{user})
			adapter := deviceWiringAdapter(t, c, tag)
			var quota *udpSessionQuota
			switch a := adapter.(type) {
			case *hysteria2Adapter:
				quota = &a.udpQuota
			case *tuicAdapter:
				quota = &a.udpQuota
			default:
				t.Fatalf("adapter=%T", adapter)
			}
			quota.mu.Lock()
			quota.limit = 1
			quota.mu.Unlock()
			env := deviceWiringEnv{t: t, port: port, user: user, adapter: adapter}

			first, err := tc.openUDP(env, udpEcho)
			if err != nil {
				t.Fatalf("第一个 UDP 会话：%v", err)
			}
			defer first.Close()
			if extra, err := tc.openUDP(env, udpEcho); err == nil {
				_ = extra.Close()
				t.Fatal("到上限后新的 UDP 会话仍被放行")
			}
			_ = first.Close()
			if ok, why := waitFor(3*time.Second, func() (bool, string) {
				quota.mu.Lock()
				defer quota.mu.Unlock()
				return len(quota.byUser) == 0, fmt.Sprintf("在途=%v", quota.byUser)
			}); !ok {
				t.Fatalf("关掉会话后名额没归还：%s", why)
			}
			again, err := tc.openUDP(env, udpEcho)
			if err != nil {
				t.Fatalf("名额归还后新会话仍被拒：%v", err)
			}
			_ = again.Close()
		})
	}
}

func TestOnlineDevicesWiringSSUDP(t *testing.T) {
	prev := ssUDPIdleTimeout
	ssUDPIdleTimeout = 400 * time.Millisecond
	t.Cleanup(func() { ssUDPIdleTimeout = prev })

	echo := startUDPWiringEcho(t)
	user := core.User{ID: 7250, UUID: "device-wiring-udp-ss", DeviceLimit: 1}
	c, port, tag := startLifecycleCore(t, lifecycleProto{name: "shadowsocks", raw: map[string]any{"method": "aes-128-gcm"}}, []core.User{user})
	adapter := deviceWiringAdapter(t, c, tag)
	ss := adapter.(*shadowsocksAdapter)
	devices := devicesOf(t, adapter)
	online := func() []string { return adapter.OnlineIPs()[user.ID] }

	newClient := func() (net.PacketConn, func()) {
		raw, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			t.Fatalf("newClient DialUDP: %v", err)
		}
		method, err := SS.CreateMethod(context.Background(), "aes-128-gcm", SS.MethodOptions{Password: user.UUID})
		if err != nil {
			_ = raw.Close()
			t.Fatalf("newClient CreateMethod: %v", err)
		}
		pc := method.DialPacketConn(raw)
		return pc, func() { _ = raw.Close() }
	}

	roundTrip := func(pc net.PacketConn, payload string) error {
		if _, err := pc.WriteTo([]byte(payload), echo.addr()); err != nil {
			return fmt.Errorf("roundTrip WriteTo: %w", err)
		}
		if err := pc.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			return fmt.Errorf("roundTrip SetReadDeadline: %w", err)
		}
		buf := make([]byte, 2048)
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			return fmt.Errorf("roundTrip ReadFrom: %w", err)
		}
		if string(buf[:n]) != payload {
			return fmt.Errorf("roundTrip payload mismatch: got %q want %q", buf[:n], payload)
		}
		return nil
	}

	// 第 1 步：别的设备占满名额时被拒、不留记录。
	if !devices.enter(user, deviceWiringOtherIP) {
		t.Fatalf("第 1 步：devices.enter(%s) 失败", deviceWiringOtherIP)
	}
	client0, closeClient0 := newClient()
	defer closeClient0()
	if _, err := client0.WriteTo([]byte("step1-probe"), echo.addr()); err != nil {
		t.Fatalf("第 1 步：client0 WriteTo: %v", err)
	}
	if err := client0.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatalf("第 1 步：client0 SetReadDeadline: %v", err)
	}
	buf1 := make([]byte, 2048)
	if _, _, err := client0.ReadFrom(buf1); err == nil {
		t.Fatalf("第 1 步：500ms 内 ReadFrom 应当超时，但收到了回包")
	}
	if cnt := ssUDPSessionCount(ss); cnt != 0 {
		t.Fatalf("第 1 步：ssUDPSessionCount(ss)=%d，期望 0", cnt)
	}
	if live := liveSessionsOf(adapter); live != 0 {
		t.Fatalf("第 1 步：liveSessionsOf(adapter)=%d，期望 0", live)
	}
	devices.leave(user, deviceWiringOtherIP)
	closeClient0()

	// 第 2 步：同地址多包只算一个设备、一个会话。
	clientA, closeClientA := newClient()
	defer closeClientA()
	for i := 1; i <= 5; i++ {
		payload := fmt.Sprintf("step2-payload-%d", i)
		if err := roundTrip(clientA, payload); err != nil {
			t.Fatalf("第 2 步：roundTrip %d 失败: %v", i, err)
		}
	}
	if got := online(); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		t.Fatalf("第 2 步：online()=%v，期望 [127.0.0.1]", got)
	}
	if cnt := ssUDPSessionCount(ss); cnt != 1 {
		t.Fatalf("第 2 步：ssUDPSessionCount(ss)=%d，期望 1", cnt)
	}
	if !c.UpgradeBusy() {
		t.Fatal("已有 SS UDP 会话，升级检查却报告空闲")
	}
	if live := liveSessionsOf(adapter); live != 1 {
		t.Fatalf("第 2 步：liveSessionsOf(adapter)=%d，期望 1", live)
	}

	// 第 3 步：同 IP 第二个地址：另一个会话，仍是一个设备。
	clientB, closeClientB := newClient()
	defer closeClientB()
	if err := roundTrip(clientB, "step3-payload-b"); err != nil {
		t.Fatalf("第 3 步：clientB roundTrip 失败: %v", err)
	}
	if cnt := ssUDPSessionCount(ss); cnt != 2 {
		t.Fatalf("第 3 步：ssUDPSessionCount(ss)=%d，期望 2", cnt)
	}
	if got := online(); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		t.Fatalf("第 3 步：online()=%v，期望 [127.0.0.1]", got)
	}
	if devices.enter(user, deviceWiringOtherIP) {
		t.Fatalf("第 3 步：名额已被本机占着，devices.enter(%s) 应当为假", deviceWiringOtherIP)
	}

	// 第 4 步：会话关掉才离线；B 空闲被回收后 A 还在用，仍在线。
	stopA, doneA := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(doneA)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		seq := 0
		for {
			select {
			case <-stopA:
				return
			case <-ticker.C:
				seq++
				_ = roundTrip(clientA, fmt.Sprintf("step4-keepalive-%d", seq))
			}
		}
	}()

	if ok, why := waitFor(3*time.Second, func() (bool, string) {
		cnt := ssUDPSessionCount(ss)
		return cnt == 1, fmt.Sprintf("会话数=%d", cnt)
	}); !ok {
		close(stopA)
		t.Fatalf("第 4 步：等待 B 空闲回收超时：%s", why)
	}
	if got := online(); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		close(stopA)
		t.Fatalf("第 4 步：B 回收后 A 活跃，online()=%v，期望 [127.0.0.1]", got)
	}

	// 第 5 步：停掉 A 的 goroutine；等全部回收离线。
	close(stopA)
	<-doneA
	if ok, why := waitFor(3*time.Second, func() (bool, string) {
		cnt := ssUDPSessionCount(ss)
		ips := online()
		live := liveSessionsOf(adapter)
		return cnt == 0 && len(ips) == 0 && live == 0, fmt.Sprintf("ssUDPCount=%d onlineLen=%d liveSessions=%d (online=%v)", cnt, len(ips), live, ips)
	}); !ok {
		t.Fatalf("第 5 步：等待 A 回收并离线超时：%s", why)
	}

	// 第 6 步：回收后能重建。
	if err := roundTrip(clientA, "step6-payload-reconnect"); err != nil {
		t.Fatalf("第 6 步：A 重连 roundTrip 失败: %v", err)
	}
	if cnt := ssUDPSessionCount(ss); cnt != 1 {
		t.Fatalf("第 6 步：A 重建后 ssUDPSessionCount(ss)=%d，期望 1", cnt)
	}
}

func TestOnlineDevicesWiringSS2022UDP(t *testing.T) {
	prev := ssUDPIdleTimeout
	ssUDPIdleTimeout = 400 * time.Millisecond
	t.Cleanup(func() { ssUDPIdleTimeout = prev })

	echo := startUDPWiringEcho(t)
	method := "2022-blake3-aes-128-gcm"
	user := core.User{ID: 7251, UUID: "device-wiring-udp-ss2022", DeviceLimit: 1}
	c, _, tag := startLifecycleCore(t, lifecycleProto{
		name: "shadowsocks",
		raw: map[string]any{
			"method":   method,
			"password": base64.StdEncoding.EncodeToString(ss2022TestIPSK(16)),
		},
	}, []core.User{user})
	adapter := deviceWiringAdapter(t, c, tag)
	ss, ok := adapter.(*ss2022Adapter)
	if !ok {
		t.Fatalf("adapter is %T, want *ss2022Adapter", adapter)
	}
	devices := devicesOf(t, adapter)
	online := func() []string { return adapter.OnlineIPs()[user.ID] }

	newClient := func() (net.PacketConn, func()) {
		pc := ss2022UDPTestClient(t, ss, method, ss2022TestClientPSKs(ss, user.UUID), nil)
		return pc, func() {
			if c, ok := pc.(io.Closer); ok {
				_ = c.Close()
			}
		}
	}

	roundTrip := func(pc net.PacketConn, payload string) error {
		if _, err := pc.WriteTo([]byte(payload), echo.addr()); err != nil {
			return fmt.Errorf("roundTrip WriteTo: %w", err)
		}
		if err := pc.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			return fmt.Errorf("roundTrip SetReadDeadline: %w", err)
		}
		buf := make([]byte, 2048)
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			return fmt.Errorf("roundTrip ReadFrom: %w", err)
		}
		if string(buf[:n]) != payload {
			return fmt.Errorf("roundTrip payload mismatch: got %q want %q", buf[:n], payload)
		}
		return nil
	}

	if !devices.enter(user, deviceWiringOtherIP) {
		t.Fatalf("第 1 步：devices.enter(%s) 失败", deviceWiringOtherIP)
	}
	client0, closeClient0 := newClient()
	defer closeClient0()
	if _, err := client0.WriteTo([]byte("step1-probe"), echo.addr()); err != nil {
		t.Fatalf("第 1 步：client0 WriteTo: %v", err)
	}
	if err := client0.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatalf("第 1 步：client0 SetReadDeadline: %v", err)
	}
	buf1 := make([]byte, 2048)
	if _, _, err := client0.ReadFrom(buf1); err == nil {
		t.Fatalf("第 1 步：500ms 内 ReadFrom 应当超时，但收到了回包")
	}
	if cnt := ss2022UDPSessionCount(ss); cnt != 0 {
		t.Fatalf("第 1 步：ss2022UDPSessionCount=%d，期望 0", cnt)
	}
	if live := liveSessionsOf(adapter); live != 0 {
		t.Fatalf("第 1 步：liveSessionsOf=%d，期望 0", live)
	}
	devices.leave(user, deviceWiringOtherIP)
	closeClient0()

	clientA, closeClientA := newClient()
	defer closeClientA()
	for i := 1; i <= 5; i++ {
		payload := fmt.Sprintf("step2-payload-%d", i)
		if err := roundTrip(clientA, payload); err != nil {
			t.Fatalf("第 2 步：roundTrip %d 失败: %v", i, err)
		}
	}
	if got := online(); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		t.Fatalf("第 2 步：online()=%v，期望 [127.0.0.1]", got)
	}
	if cnt := ss2022UDPSessionCount(ss); cnt != 1 {
		t.Fatalf("第 2 步：ss2022UDPSessionCount=%d，期望 1", cnt)
	}
	if live := liveSessionsOf(adapter); live != 1 {
		t.Fatalf("第 2 步：liveSessionsOf=%d，期望 1", live)
	}

	clientB, closeClientB := newClient()
	defer closeClientB()
	if err := roundTrip(clientB, "step3-payload-b"); err != nil {
		t.Fatalf("第 3 步：clientB roundTrip 失败: %v", err)
	}
	if cnt := ss2022UDPSessionCount(ss); cnt != 2 {
		t.Fatalf("第 3 步：ss2022UDPSessionCount=%d，期望 2", cnt)
	}
	if got := online(); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		t.Fatalf("第 3 步：online()=%v，期望 [127.0.0.1]", got)
	}
	if devices.enter(user, deviceWiringOtherIP) {
		t.Fatalf("第 3 步：名额已被本机占着，devices.enter(%s) 应当为假", deviceWiringOtherIP)
	}

	stopA, doneA := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(doneA)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		seq := 0
		for {
			select {
			case <-stopA:
				return
			case <-ticker.C:
				seq++
				_ = roundTrip(clientA, fmt.Sprintf("step4-keepalive-%d", seq))
			}
		}
	}()

	if ok, why := waitFor(3*time.Second, func() (bool, string) {
		cnt := ss2022UDPSessionCount(ss)
		return cnt == 1, fmt.Sprintf("会话数=%d", cnt)
	}); !ok {
		close(stopA)
		t.Fatalf("第 4 步：等待 B 空闲回收超时：%s", why)
	}
	if got := online(); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		close(stopA)
		t.Fatalf("第 4 步：B 回收后 A 活跃，online()=%v，期望 [127.0.0.1]", got)
	}

	close(stopA)
	<-doneA
	if ok, why := waitFor(3*time.Second, func() (bool, string) {
		cnt := ss2022UDPSessionCount(ss)
		ips := online()
		live := liveSessionsOf(adapter)
		return cnt == 0 && len(ips) == 0 && live == 0, fmt.Sprintf("ss2022Count=%d onlineLen=%d live=%d (online=%v)", cnt, len(ips), live, ips)
	}); !ok {
		t.Fatalf("第 5 步：等待 A 回收并离线超时：%s", why)
	}

	if err := roundTrip(clientA, "step6-payload-reconnect"); err != nil {
		t.Fatalf("第 6 步：A 重连 roundTrip 失败: %v", err)
	}
	if cnt := ss2022UDPSessionCount(ss); cnt != 1 {
		t.Fatalf("第 6 步：A 重建后 ss2022UDPSessionCount=%d，期望 1", cnt)
	}
}

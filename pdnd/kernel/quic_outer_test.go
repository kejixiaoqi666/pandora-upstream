package kernel

// 热升级后的上一代排空时只关空着的外层 QUIC 连接（outer_idle.go），Hysteria2 与 TUIC 各走一遍
// 真入站、真客户端。判空闲的「此刻」由测试经 closeIdleOuterAt 给出，不真等空闲时限；
// 流与 UDP 会话的进出、最后收发时刻仍是真栈上的。本文件还放两份 QUIC 用例共用的夹具
// （qo 前缀）。用户与口令全是虚构的。

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	gofrsuuid "github.com/gofrs/uuid/v5"
	"github.com/google/uuid"
	hy2 "github.com/sagernet/sing-quic/hysteria2"
	tuic "github.com/sagernet/sing-quic/tuic"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// qoQUICClient 是 sing-quic 的 hy2 与 TUIC 客户端共有的那几个方法。
type qoQUICClient interface {
	DialConn(ctx context.Context, destination M.Socksaddr) (net.Conn, error)
	ListenPacket(ctx context.Context) (net.PacketConn, error)
	CloseWithError(err error) error
}

var qoQUICProtos = []string{"hysteria2", "tuic"}

func qoQUICUser(id int64) core.User {
	return core.User{ID: id, UUID: uuid.NewString()}
}

// qoStartQUICCore 起一个只有这一个 hy2 / TUIC 入站的 NativeCore（直连出站）；log 为 nil 时用缺省 logger。
func qoStartQUICCore(t *testing.T, proto string, user core.User, log *slog.Logger) (*NativeCore, Adapter, int) {
	t.Helper()
	allowLoopbackTargets(t)
	port := reservePort(t)
	c := NewNativeCoreWithLogger(nil, log)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	tag := "qo-" + proto
	raw := deviceWiringTLSRaw(map[string]any{"network": "udp"})(t)
	if err := c.ApplyInbound(&core.InboundConfig{Tag: tag, Protocol: proto, Listen: "127.0.0.1", Port: port, Raw: raw}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.AddUsers(tag, []core.User{user}); err != nil {
		t.Fatal(err)
	}
	return c, deviceWiringAdapter(t, c, tag), port
}

// qoNewQUICClient 建一个连到本机入站的客户端；QUIC 连接在第一次开流或开 UDP 会话时才建。
// 返回的通道在客户端关掉某条 QUIC 连接的 UDP socket 时收到一次：客户端认出连接已断（被服务端关、
// 或自己关）就关 socket，之后的请求才会开新连接。
func qoNewQUICClient(t *testing.T, proto string, port int, user core.User) (qoQUICClient, <-chan struct{}) {
	t.Helper()
	ctx := context.Background()
	dialer := &qoWatchDialer{Dialer: outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil), closed: make(chan struct{}, 8)}
	server := M.ParseSocksaddrHostPort("127.0.0.1", uint16(port))
	var (
		client qoQUICClient
		err    error
	)
	switch proto {
	case "hysteria2":
		client, err = hy2.NewClient(hy2.ClientOptions{Context: ctx, Dialer: dialer, ServerAddress: server, Password: user.UUID, TLSConfig: deviceWiringQUICClientTLS()})
	case "tuic":
		id := gofrsuuid.Must(gofrsuuid.FromString(user.UUID))
		client, err = tuic.NewClient(tuic.ClientOptions{Context: ctx, Dialer: dialer, ServerAddress: server, TLSConfig: deviceWiringQUICClientTLS(), UUID: [16]byte(id), Password: user.UUID})
	default:
		t.Fatalf("未知协议 %s", proto)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.CloseWithError(nil) })
	return client, dialer.closed
}

// qoWatchDialer 记下客户端拨出的 socket 何时被关。
type qoWatchDialer struct {
	N.Dialer
	closed chan struct{}
}

func (d *qoWatchDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, destination)
	if err != nil {
		return nil, err
	}
	return &qoWatchedConn{Conn: conn, closed: d.closed}, nil
}

type qoWatchedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *qoWatchedConn) Close() error {
	c.once.Do(func() {
		select {
		case c.closed <- struct{}{}:
		default:
		}
	})
	return c.Conn.Close()
}

// qoOuterState 是适配器外层会话表此刻的样子。
type qoOuterState struct {
	conns, streams, udp int
	keys                []any
}

func qoOuterSnapshot(a Adapter) qoOuterState {
	o := a.(outerTracker).outerSessionTable()
	o.mu.Lock()
	defer o.mu.Unlock()
	var st qoOuterState
	for k, s := range o.m {
		st.conns++
		st.streams += s.streams
		st.udp += len(s.udp)
		st.keys = append(st.keys, k)
	}
	return st
}

func (s qoOuterState) String() string {
	return fmt.Sprintf("连接=%d 流=%d UDP=%d", s.conns, s.streams, s.udp)
}

func qoWaitOuter(t *testing.T, a Adapter, what string, cond func(qoOuterState) bool) qoOuterState {
	t.Helper()
	var st qoOuterState
	if ok, why := waitFor(5*time.Second, func() (bool, string) {
		st = qoOuterSnapshot(a)
		return cond(st), st.String()
	}); !ok {
		t.Fatalf("等不到%s：%s", what, why)
	}
	return st
}

func TestCloseIdleOuterQUIC(t *testing.T) {
	for i, proto := range qoQUICProtos {
		t.Run(proto, func(t *testing.T) {
			t.Parallel()
			qoCheckCloseIdleOuter(t, proto, int64(7610+i))
		})
	}
}

func qoCheckCloseIdleOuter(t *testing.T, proto string, userID int64) {
	// 空闲时限取得很长：每一步判空闲的此刻由测试给出，真实时间只过去几毫秒。
	const after = time.Minute
	ctx := context.Background()
	tcpEcho := startLifecycleEcho(t, false)
	udpEcho := startUDPWiringEcho(t)
	udpTarget := M.SocksaddrFromNet(udpEcho.addr())
	user := qoQUICUser(userID)
	c, adapter, port := qoStartQUICCore(t, proto, user, nil)
	client, socketClosed := qoNewQUICClient(t, proto, port, user)

	stream, err := client.DialConn(ctx, M.SocksaddrFromNet(tcpEcho.addr()))
	if err != nil {
		t.Fatal(err)
	}
	if err := echoOnce(stream, "held"); err != nil {
		t.Fatal(err)
	}
	udp, err := client.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := deviceWiringUDPEcho(udp, udpTarget, udpEcho.nextPayload()); err != nil {
		t.Fatal(err)
	}
	first := qoOuterSnapshot(adapter)
	if first.conns != 1 || first.streams != 1 || first.udp != 1 {
		t.Fatalf("一条流加一个 UDP 会话后外层会话表=%s，期望 连接=1 流=1 UDP=1", first)
	}

	// 一、有在途 TCP 流：远超时限（UDP 也早过了时限）也不关，流照常收发。
	if n := c.closeIdleOuterAt(time.Now().Add(time.Hour), after); n != 0 {
		t.Fatalf("有在途流的连接被关了 %d 条", n)
	}
	if err := echoOnce(stream, "still-held"); err != nil {
		t.Fatalf("在途的流断了：%v", err)
	}

	// 二、流关掉，只剩一直在收发的 UDP 会话：流走后已满时限，但 UDP 在那之后还收发过，不关。
	_ = stream.Close()
	qoWaitOuter(t, adapter, "流离开外层会话表", func(s qoOuterState) bool { return s.conns == 1 && s.streams == 0 && s.udp == 1 })
	streamGone := time.Now()
	if err := deviceWiringUDPEcho(udp, udpTarget, udpEcho.nextPayload()); err != nil {
		t.Fatal(err)
	}
	if n := c.closeIdleOuterAt(streamGone.Add(after), after); n != 0 {
		t.Fatalf("UDP 会话还在收发，连接却被关了 %d 条", n)
	}
	if err := deviceWiringUDPEcho(udp, udpTarget, udpEcho.nextPayload()); err != nil {
		t.Fatalf("没关连接，UDP 会话却不通了：%v", err)
	}

	// 三、UDP 也停下：空闲未满时限不关，满了关这 1 条，其上的 UDP 会话随之收发不了。
	if n := c.closeIdleOuterAt(time.Now(), after); n != 0 {
		t.Fatalf("刚停下、空闲未满时限就关了 %d 条", n)
	}
	if n := c.closeIdleOuterAt(time.Now().Add(after), after); n != 1 {
		t.Fatalf("空闲满时限后关了 %d 条连接，期望 1", n)
	}
	qoWaitOuter(t, adapter, "关掉的连接注销", func(s qoOuterState) bool { return s.conns == 0 })
	if ok, why := waitFor(5*time.Second, func() (bool, string) {
		n := liveSessionsOf(adapter)
		return n == 0, fmt.Sprintf("服务端在途会话=%d", n)
	}); !ok {
		t.Fatalf("连接关了，服务端的 UDP 会话还在：%s", why)
	}
	select {
	case <-socketClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("服务端关了连接，客户端 5 秒内没认出来（没关这条连接的 socket）")
	}

	// 四、客户端下一个请求开新连接成功；新连接有在途流时不关。
	next, err := client.DialConn(ctx, M.SocksaddrFromNet(tcpEcho.addr()))
	if err != nil {
		t.Fatalf("关掉空闲连接后开流失败：%v", err)
	}
	defer next.Close()
	if err := echoOnce(next, "reconnected"); err != nil {
		t.Fatalf("关掉空闲连接后下一个请求失败：%v", err)
	}
	st := qoOuterSnapshot(adapter)
	if st.conns != 1 || st.streams != 1 || st.keys[0] == first.keys[0] {
		t.Fatalf("新请求后外层会话表=%s（与旧连接同一条=%v），期望一条新连接、一条流", st, st.conns == 1 && st.keys[0] == first.keys[0])
	}
	if n := c.CloseIdleOuter(0); n != 0 {
		t.Fatalf("新连接有在途流，CloseIdleOuter 仍关了 %d 条", n)
	}
	if n := c.closeIdleOuterAt(time.Now().Add(time.Hour), after); n != 0 {
		t.Fatalf("新连接有在途流，远超时限时关了 %d 条", n)
	}
	if err := echoOnce(next, "reconnected-held"); err != nil {
		t.Fatalf("新连接上的流断了：%v", err)
	}

	// 只有流、没有 UDP 的连接：流刚走时空闲未满时限不关，满了才关。
	_ = next.Close()
	qoWaitOuter(t, adapter, "新连接上的流离开", func(s qoOuterState) bool { return s.conns == 1 && s.streams == 0 })
	if n := c.closeIdleOuterAt(time.Now(), after); n != 0 {
		t.Fatalf("流刚关、空闲未满时限就关了 %d 条", n)
	}
	if n := c.closeIdleOuterAt(time.Now().Add(after), after); n != 1 {
		t.Fatalf("流关后空闲满时限关了 %d 条，期望 1", n)
	}
}

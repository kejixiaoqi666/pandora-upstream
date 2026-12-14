package kernel

// sing-mux 多路复用：sing-box 的 multiplex、mihomo 的 smux（smux / yamux / h2mux，可带填充）。
//
// 客户端把一个复用会话当作一条到 sp.mux.sing-box.arpa:444 的普通 TCP 代理请求发出。
// VLESS / VMess / Trojan / Shadowsocks 在认证、登记用户会话与在线设备之后见到这个
// 目标就交到 serveSingMux，由 sing-mux 认出是哪种复用、带不带填充。
//
// 口径：
//   - 服务端不强制填充：带不带都收，后台只决定订阅里的客户端带不带。
//   - 不开 TCP Brutal（要服务器装内核模块）；客户端问起时 sing-mux 回「未启用」。
//   - 外层连接就是一个用户会话：吊销用户关外层，里面的子流跟着断；子流各自走路由，
//     路由元数据的协议名与外层相同（按协议写的路由规则对复用里的流量同样生效），
//     共用该用户的限速桶，流量记在该用户的计数器上。sing-mux 不等子流结束就让外层处理返回，
//     外层会话随之注销，所以每条子流转发期间自己 retain 计数器、结束再 release，
//     外层注销后快照也不会把还在用的计数器删掉（删了，后面的字节就加在没人上报的计数器上）。
//   - UDP 子流按包路由，每个目标占一个上游 socket，计入本入站该用户的 UDP 会话名额。
//   - sing-mux 用裸 go 起子流（v0.3.7 server.go），不经适配器的连接 goroutine：两个回调入口
//     自己进入站的 wg（singMuxTrack；ShadowTLS 接的是内层 SS 的，它的 Close 末尾关内层），
//     适配器 Close 等完 wg 才返回，所以 Close 正常等完时最终快照晚于子流的计数。关停、换代经
//     closeAdapterBounded 最多等 adapterCloseTimeout（缺省 3 秒），超时就不再等，那时仍在
//     转发的子流记不全。两个入口自己 recover（路由、拨号、回写里的 panic 只断这一条子流）。

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	mux "github.com/sagernet/sing-mux"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"golang.org/x/time/rate"
)

// isSingMuxDestination 判断请求目标是不是 sing-mux 约定的复用地址。
func isSingMuxDestination(host string, port uint16) bool {
	return port == mux.Destination.Port && host == mux.Destination.Fqdn
}

// singMuxUDPMaxPacket 是复用里一个 UDP 包的上限（帧长字段是 16 位）。
const singMuxUDPMaxPacket = 65535

// singMuxEnv 是一个入站交给复用会话的东西，按连接取（限速桶跟着用户走）。
type singMuxEnv struct {
	protocol string // 路由元数据里的协议名，与外层一致
	plane    DataPlane
	limiter  *rate.Limiter
	udpQuota *udpSessionQuota
	connErr  connErrorReporter
	// track 把一条子流记进入站的 wg，返回这个 wg（收尾时 Done）；入站已关时返回 nil。
	// 必填（见 singMuxTrack）：漏接的入站一跑子流就会 panic，接线用例 TestSingMuxServesProxyProtocols 当场抓到。
	// 返回 wg 而不是 wg.Done：方法值会逃逸，每条子流多一次分配。
	track func() *sync.WaitGroup
}

// singMuxTrack 给 singMuxEnv.track：入站没关就 wg.Add(1)。与适配器 Close 用同一把锁、同一个
// closed，Close 置 closed 之后不会再有 Add，它的 wg.Wait 不会漏等也不会和 Add 赛跑。
func singMuxTrack(mu *sync.RWMutex, closed *bool, wg *sync.WaitGroup) func() *sync.WaitGroup {
	return func() *sync.WaitGroup {
		mu.RLock()
		defer mu.RUnlock()
		if *closed {
			return nil
		}
		wg.Add(1)
		return wg
	}
}

// serveSingMux 在已认证的连接上跑复用会话，直到客户端关闭或会话出错。
// stream 是解密后的明文流（VMess / SS 的读写各自分块加解密），conn 是底层连接，用作地址与关闭。
func serveSingMux(ctx context.Context, conn net.Conn, stream io.ReadWriter, user core.User, sess *userSession, env singMuxEnv) error {
	h := &singMuxHandler{env: env, user: user, sess: sess, remote: conn.RemoteAddr()}
	service, err := mux.NewService(mux.ServiceOptions{
		NewStreamContext: func(ctx context.Context, _ net.Conn) context.Context { return ctx },
		Logger:           logger.NOP(),
		HandlerEx:        h,
	})
	if err != nil {
		return err
	}
	muxConn := conn
	if stream != nil {
		muxConn = &singMuxStreamConn{Conn: conn, stream: stream}
	}
	source := M.SocksaddrFromNet(conn.RemoteAddr()).Unwrap()
	//nolint:staticcheck // NewConnection 返回会话的结束原因，NewConnectionEx 只记日志
	return service.NewConnection(ctx, muxConn, M.Metadata{Source: source, Destination: mux.Destination})
}

// singMuxStreamConn 让复用会话读写明文流，地址、截止时间与关闭仍走底层连接。
type singMuxStreamConn struct {
	net.Conn
	stream io.ReadWriter
}

func (c *singMuxStreamConn) Read(p []byte) (int, error)  { return c.stream.Read(p) }
func (c *singMuxStreamConn) Write(p []byte) (int, error) { return c.stream.Write(p) }

type singMuxHandler struct {
	env    singMuxEnv
	user   core.User
	sess   *userSession
	remote net.Addr
}

func (h *singMuxHandler) meta(network string, source, destination M.Socksaddr) route.Meta {
	return route.Meta{
		Domain: destination.Fqdn, IP: destination.Addr, Port: destination.Port,
		Network: network, Protocol: h.env.protocol,
		SourceIP: source.Addr, SourcePort: source.Port, UserID: h.user.ID,
	}
}

func (h *singMuxHandler) NewConnectionEx(ctx context.Context, conn net.Conn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	wg := h.env.track()
	if wg == nil {
		_ = N.CloseOnHandshakeFailure(conn, onClose, net.ErrClosed)
		return
	}
	defer wg.Done()
	defer recoverConnPanic(conn)
	upstream, err := h.env.plane.DialTCP(ctx, h.meta("tcp", source, destination), destination)
	if err != nil {
		h.env.connErr.addr(StageSession, h.remote, err)
		_ = N.CloseOnHandshakeFailure(conn, onClose, err)
		return
	}
	defer upstream.Close()
	counter := h.sess.owner.retain(h.user)
	if counter == nil {
		_ = N.CloseOnHandshakeFailure(conn, onClose, net.ErrClosed)
		return
	}
	defer h.sess.owner.release(counter)
	// 子流没有半关闭：一侧结束即两端全关（与 AnyTLS 子流同口径）。
	core.Relay(conn, upstream, core.RelayOptions{Limiter: h.env.limiter, NoHalfClose: true, Up: counter.up, Down: counter.down})
	if onClose != nil {
		onClose(nil)
	}
}

func (h *singMuxHandler) NewPacketConnectionEx(ctx context.Context, conn N.PacketConn, source M.Socksaddr, _ M.Socksaddr, onClose N.CloseHandlerFunc) {
	wg := h.env.track()
	if wg == nil {
		_ = conn.Close()
		if onClose != nil {
			onClose(net.ErrClosed)
		}
		return
	}
	defer wg.Done()
	defer recoverConnPanic(conn)
	defer func() {
		_ = conn.Close()
		if onClose != nil {
			onClose(nil)
		}
	}()
	counter := h.sess.owner.retain(h.user)
	if counter == nil {
		return
	}
	defer h.sess.owner.release(counter)
	up, down := counter.up, counter.down
	// 计数器先占住、路由连接后建：收尾时先关上游、再放计数器，嗅探包装最后补记的上行落在占着的计数器上。
	routed := newUOTRoutedPacketConn(ctx, h.env.plane, h.meta("udp", source, M.Socksaddr{}), uotUDPLimits{
		quota: h.env.udpQuota, userID: h.user.ID, limiter: h.env.limiter,
		bill: func(n int64) { up.Add(n) },
		onDrop: func(err error) {
			if errors.Is(err, errUOTTargetLimit) {
				err = udpSessionLimitError(h.env.protocol)
			}
			h.env.connErr.addr(StageSession, h.remote, err)
		},
	})
	defer routed.Close()
	feedDone := make(chan struct{})
	goGuarded(conn, func() {
		defer close(feedDone)
		// 客户端关了这条子流就结束整个 UDP 会话：关掉 routed，下面读上游的循环随之返回。
		defer routed.Close()
		buffer := buf.NewPacket()
		defer buffer.Release()
		for {
			buffer.Reset()
			// ReadPacket 保留域名目标（net.PacketConn 的 ReadFrom 会丢掉它）。
			destination, err := conn.ReadPacket(buffer)
			if err != nil {
				return
			}
			if n, _ := routed.WriteTo(buffer.Bytes(), destination); n > 0 {
				up.Add(int64(n))
			}
		}
	})
	// 任何退出（含下行写 panic）都先关两端、等喂包协程收尾，才轮到上面的 release 与 wg.Done
	// （defer 后进先出）：喂包协程可能正卡在写上游，返回后还要 Add。关 conn 让它的 ReadPacket
	// 返回；关 routed 取消 routed 的 ctx，卡在限速令牌（hy2WaitTokens）或域名解析上的喂包协程
	// 随之立刻返回，否则这里要等令牌到账、解析超时才能收尾。
	defer func() {
		_ = conn.Close()
		_ = routed.Close()
		<-feedDone
	}()
	writer := bufio.NewNetPacketWriter(conn)
	packet := make([]byte, singMuxUDPMaxPacket)
	for {
		n, addr, err := routed.ReadFrom(packet)
		if err != nil {
			break
		}
		down.Add(int64(n))
		if _, err := writer.WriteTo(packet[:n], addr); err != nil {
			break
		}
	}
}

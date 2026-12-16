package hysteria2

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/internal/nativewire/hysteria2/internal/protocol"
	"github.com/aegispanel/nodeagent/internal/nativewire/quiclife"
	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/http3"
	"github.com/sagernet/quic-go/quicvarint"
	qtls "github.com/sagernet/sing-quic"
	congestion_meta1 "github.com/sagernet/sing-quic/congestion_meta1"
	congestion_meta2 "github.com/sagernet/sing-quic/congestion_meta2"
	"github.com/sagernet/sing-quic/hysteria"
	hyCC "github.com/sagernet/sing-quic/hysteria/congestion"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/auth"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/ntp"
	aTLS "github.com/sagernet/sing/common/tls"
)

type ServiceOptions struct {
	Context               context.Context
	Logger                logger.Logger
	BrutalDebug           bool
	SendBPS               uint64
	ReceiveBPS            uint64
	IgnoreClientBandwidth bool
	// ServerCaps 是节点声明的 HY3 能力位。0 表示不协商，认证响应不带
	// Hysteria-Caps 头，行为与 HY2 完全一致。
	ServerCaps hy3wire.Capability
	// AdaptiveBrutal 开启后按实测 RTT 闭环调整 Brutal 目标速率；
	// 只在走 Brutal 时生效（客户端声明了 rx，且没有强制 BBR）。
	AdaptiveBrutal bool
	// BrutalMinBPS 是降速下限（bps），非正或用 1 Mbps。
	BrutalMinBPS uint64
	// BrutalProbeInterval 是降速后的试探周期，非正或用 30s。
	BrutalProbeInterval time.Duration
	// BrutalCapBPS 是服务端允许的 Brutal 最高速率（bps），0 表示只受 SendBPS 限制。
	BrutalCapBPS       uint64
	SalamanderPassword string
	// Obfs2Password 非空时用 HY3 的 obfs2 混淆（hy3wire/obfs2.go），与 Salamander 互斥。
	// 开了它的入站只有 HY3 客户端能连；能力位里自动带上 obfs2。
	Obfs2Password string
	// PortPool 是 HY3 portpool 能挑的端口（主端口加跳跃端口），PortPoolInterval 是
	// 建议客户端换端口的间隔。没协商 portpool 时不用。
	PortPool         []uint16
	PortPoolInterval time.Duration
	// MASQUEMode 决定是否在同一监听上接标准 RFC 9298 CONNECT-UDP（hy3_masque.go）。
	MASQUEMode  MASQUEMode
	TLSConfig   aTLS.ServerConfig
	UDPDisabled bool
	UDPTimeout  time.Duration
	// UDPQueueSize 是每个 UDP 会话的接收队列长度，非正值用 DefaultUDPQueueSize。
	UDPQueueSize int
	// PreAuthHeaderTimeout 是认证前每条请求流读请求头的时限（Pandora 改动），超时只拒
	// 这条流；非正值用 DefaultPreAuthHeaderTimeout。
	PreAuthHeaderTimeout time.Duration
	// PreAuthIdleTimeout 是未认证连接没有在途请求时的空闲时限（Pandora 改动），到点
	// 关连接；非正值用 DefaultPreAuthIdleTimeout。
	PreAuthIdleTimeout time.Duration
	Handler            ServerHandler
	MasqueradeHandler  http.Handler
}

type ServerHandler interface {
	N.TCPConnectionHandlerEx
	N.UDPConnectionHandlerEx
}

type Service[U comparable] struct {
	ctx                   context.Context
	logger                logger.Logger
	brutalDebug           bool
	sendBPS               uint64
	receiveBPS            uint64
	ignoreClientBandwidth bool
	serverCaps            hy3wire.Capability
	adaptiveBrutal        bool
	brutalMinBPS          uint64
	brutalProbeInterval   time.Duration
	brutalCapBPS          uint64
	// brutalBudget 在 BrutalCapBPS > 0 时建：cap 是每用户总预算，按该用户当前
	// 的连接数平分（brutal_budget.go），防同一用户开多条连接绕过封顶。
	brutalBudget       *brutalBudget[U]
	salamanderPassword string
	obfs2              *obfs2Obfs
	// HY3 的 portpool 与 mp（hy3_negotiate.go、hy3_link.go）。portPoolSecret 按进程随机。
	portPool             []uint16
	portPoolInterval     time.Duration
	portPoolSecret       []byte
	mpGroups             mpRegistry[U]
	masqueMode           MASQUEMode
	tlsConfig            aTLS.ServerConfig
	quicConfig           *quic.Config
	userAccess           sync.RWMutex
	userMap              map[string]U
	udpDisabled          bool
	udpTimeout           time.Duration
	udpQueueSize         int
	preAuthHeaderTimeout time.Duration
	preAuthIdleTimeout   time.Duration
	handler              ServerHandler
	masqueradeHandler    http.Handler
	quicListener         io.Closer
	connections          quiclife.Group
	quicTransport        io.Closer
	// HY3 tcp-fallback 那一路（hy3_tcpfallback.go），没开时为 nil。
	fallbackListener  io.Closer
	fallbackTransport io.Closer
	// fallbackAuthenticated 见 ServeTCPFallback；只对那一路的连接调用（对端地址是 *net.TCPAddr）。
	fallbackAuthenticated func(remote net.Addr, user U)
}

// ServerMaxIncomingStreams 是每条 QUIC 连接上对端可同时打开的双向流数（Pandora
// 改动；上游 sing-quic 是 1<<60，等于不设上限）。
//
// hy2 是 HTTP/3 服务端，认证之前的请求按伪装站点处理：http3 每接一条双向流就起
// 一个 goroutine 读请求头，hy2 又没有认证超时。不设上限时，只完成握手、不认证的
// 客户端开流不发完请求头，就能让服务端堆起任意多的 goroutine（4000 条流实测多出
// 4008 个），连接不断就一直挂着；QUIC 里开第 N 号流还会隐式打开它之前的全部流，
// 一个大编号的 STREAM 帧就能让 quic-go 建出任意多的流对象。
//
// 1024 与 Hysteria 官方服务端的 maxIncomingStreams 缺省一致。认证之后每条 TCP
// 转发占一条双向流，sing-box 等客户端用不阻塞的 OpenStream，同一条连接上同时在途
// 的 TCP 超过 1024 条时新的会报错；quic-go 没有认证后再放宽上限的接口，见报告。
const ServerMaxIncomingStreams = 1024

// 官方 hysteria 客户端 v2.8.2 起握手不发 max_datagram_frame_size（v2.11+ 只在关掉
// Chrome 模仿时省略），服务端不认就当对端不支持 DATAGRAM，UDP 下行全断。上游服务端
// 按 apernet/hysteria core/internal/protocol 的 MaxDatagramFrameSize（1200）假定对端
// 支持（提交 697203f），这里同值。守卫 kernel 的
// TestHysteria2UDPWithClientOmittingMaxDatagramFrameSize。
const assumedPeerMaxDatagramFrameSize = 1200

func NewService[U comparable](options ServiceOptions) (*Service[U], error) {
	quicConfig := &quic.Config{
		DisablePathMTUDiscovery:        !(runtime.GOOS == "windows" || runtime.GOOS == "linux" || runtime.GOOS == "android" || runtime.GOOS == "darwin"),
		EnableDatagrams:                !options.UDPDisabled,
		MaxIncomingStreams:             ServerMaxIncomingStreams,
		InitialStreamReceiveWindow:     hysteria.DefaultStreamReceiveWindow,
		MaxStreamReceiveWindow:         hysteria.DefaultStreamReceiveWindow,
		InitialConnectionReceiveWindow: hysteria.DefaultConnReceiveWindow,
		MaxConnectionReceiveWindow:     hysteria.DefaultConnReceiveWindow,
		MaxIdleTimeout:                 hysteria.DefaultMaxIdleTimeout,
		KeepAlivePeriod:                hysteria.DefaultKeepAlivePeriod,
		DisablePathManager:             true,
	}
	if quicConfig.EnableDatagrams {
		quicConfig.AssumePeerMaxDatagramFrameSize = assumedPeerMaxDatagramFrameSize
	}
	if options.BrutalMinBPS == 0 {
		options.BrutalMinBPS = hysteria.MbpsToBps
	}
	if options.BrutalProbeInterval <= 0 {
		options.BrutalProbeInterval = 30 * time.Second
	}
	if options.PreAuthHeaderTimeout <= 0 {
		options.PreAuthHeaderTimeout = DefaultPreAuthHeaderTimeout
	}
	if options.PreAuthIdleTimeout <= 0 {
		options.PreAuthIdleTimeout = DefaultPreAuthIdleTimeout
	}
	if options.MasqueradeHandler == nil {
		options.MasqueradeHandler = http.NotFoundHandler()
	}
	if len(options.TLSConfig.NextProtos()) == 0 {
		options.TLSConfig.SetNextProtos([]string{http3.NextProtoH3})
	}
	service := &Service[U]{
		ctx:                   options.Context,
		logger:                options.Logger,
		brutalDebug:           options.BrutalDebug,
		sendBPS:               options.SendBPS,
		receiveBPS:            options.ReceiveBPS,
		ignoreClientBandwidth: options.IgnoreClientBandwidth,
		serverCaps:            options.ServerCaps,
		adaptiveBrutal:        options.AdaptiveBrutal,
		brutalMinBPS:          options.BrutalMinBPS,
		brutalProbeInterval:   options.BrutalProbeInterval,
		brutalCapBPS:          options.BrutalCapBPS,
		salamanderPassword:    options.SalamanderPassword,
		masqueMode:            options.MASQUEMode,
		tlsConfig:             options.TLSConfig,
		quicConfig:            quicConfig,
		userMap:               make(map[string]U),
		udpDisabled:           options.UDPDisabled,
		udpTimeout:            options.UDPTimeout,
		udpQueueSize:          options.UDPQueueSize,
		preAuthHeaderTimeout:  options.PreAuthHeaderTimeout,
		preAuthIdleTimeout:    options.PreAuthIdleTimeout,
		handler:               options.Handler,
		masqueradeHandler:     options.MasqueradeHandler,
	}
	if options.BrutalCapBPS > 0 {
		service.brutalBudget = newBrutalBudget[U]()
	}
	if err := service.applyHY3Options(options); err != nil {
		return nil, err
	}
	return service, nil
}

func (s *Service[U]) UpdateUsers(userList []U, passwordList []string) {
	userMap := make(map[string]U)
	for i, user := range userList {
		userMap[passwordList[i]] = user
	}
	s.userAccess.Lock()
	s.userMap = userMap
	s.userAccess.Unlock()
}

// PatchUsers 增量更新口令表（Pandora 改动）：先删 remove 里的口令，再写入
// passwords[i] → users[i]。用户数上千时，一次增减几十人不必重建整张表。
func (s *Service[U]) PatchUsers(remove []string, users []U, passwords []string) {
	s.userAccess.Lock()
	defer s.userAccess.Unlock()
	for _, password := range remove {
		delete(s.userMap, password)
	}
	for i, user := range users {
		s.userMap[passwords[i]] = user
	}
}

// LookupUser 按口令查用户，供测试与诊断核对口令表。
func (s *Service[U]) LookupUser(password string) (U, bool) {
	s.userAccess.RLock()
	defer s.userAccess.RUnlock()
	user, ok := s.userMap[password]
	return user, ok
}

// UserCount 返回口令表条目数。
func (s *Service[U]) UserCount() int {
	s.userAccess.RLock()
	defer s.userAccess.RUnlock()
	return len(s.userMap)
}

func (s *Service[U]) Start(conn net.PacketConn) error {
	if s.salamanderPassword != "" {
		conn = newServerSalamanderConn(conn, []byte(s.salamanderPassword))
	} else if s.obfs2 != nil {
		conn = newServerObfs2Conn(conn, s.obfs2)
	}
	err := qtls.ConfigureHTTP3(s.tlsConfig)
	if err != nil {
		return err
	}
	listener, err := s.listen(conn)
	if err != nil {
		return err
	}
	s.quicListener = listener
	s.connections.AcceptLoops.Go(func() { s.loopConnections(listener) })
	return nil
}

// listen 自建 quic.Transport（Pandora 改动，照 sing-quic 主线 5a4e02e1e 的
// ListenWithOptions；v0.6.1 的 qtls.Listen 用 quic.Listen，两项都设不了）：
//   - 没开混淆时开无状态重置：客户端休眠后拿着失效连接发包，服务端立即回 reset，
//     客户端马上重连而不必等空闲超时。密钥按进程随机，与上游一致。
//   - 开了混淆时关版本协商包、也不开重置：随机探测包解混淆后常像未知版本的长包头或
//     短包头，回 VN 或 reset 都等于告诉探测者这里有 QUIC 服务。
//
// 自建的 Transport 不是 quic.Listen 那种单次使用的，关监听不会停它的读循环，所以
// Close 要连 Transport 一起关（它不关传入的 conn，conn 由调用方关）。
func (s *Service[U]) listen(conn net.PacketConn) (*quic.Listener, error) {
	tlsConfig, err := s.tlsConfig.STDConfig()
	if err != nil {
		return nil, err
	}
	obfsEnabled := s.salamanderPassword != "" || s.obfs2 != nil
	transport := &quic.Transport{Conn: conn, DisableVersionNegotiationPackets: obfsEnabled}
	if !obfsEnabled {
		transport.ConnectionIDGenerator = handoff.QUICIDs(conn, quic.ConnectionIDFromBytes)
		transport.StatelessResetKey = new(quic.StatelessResetKey)
		if _, err := rand.Read(transport.StatelessResetKey[:]); err != nil {
			return nil, err
		}
	}
	listener, err := transport.Listen(tlsConfig, s.quicConfig)
	if err != nil {
		_ = transport.Close()
		return nil, qtls.WrapError(err)
	}
	s.quicTransport = transport
	return listener, nil
}

func (s *Service[U]) Close() error {
	return common.Close(s.quicListener, s.fallbackListener, &s.connections,
		s.quicTransport, s.fallbackTransport)
}

func (s *Service[U]) loopConnections(listener qtls.Listener) {
	for {
		connection, err := listener.Accept(s.ctx)
		if err != nil {
			if E.IsClosedOrCanceled(err) || errors.Is(err, quic.ErrServerClosed) {
				s.logger.Debug(E.Cause(err, "listener closed"))
			} else {
				s.logger.Error(E.Cause(err, "listener closed"))
			}
			return
		}
		s.connections.Track(connection)
		go s.handleConnection(connection)
	}
}

// 认证前的约束（Pandora 改动，review-r3 #4、round-r5）。hy2 是 HTTP/3 服务端，认证
// 之前的请求按伪装站点处理。上游把连接整个交给 http3.Server.ServeQUICConn：每接一条
// 双向流就起一个 goroutine 读请求头，HEADERS 帧声明多长就先分配多大（至多 1MB），
// 又没有任何时限——只完成握手、不认证的客户端开满流、每条只发半个 HEADERS，每条
// 连接就能无限期挂住约 1032 个 goroutine 与数 MB 到 1GB 内存。现在由本包自己收流
// （不 fork quic-go / http3：http3 的 NewRawServerConn 与 HandleRequestStream 是公开
// 接口，控制流与 SETTINGS 帧和 ServeQUICConn 发的一样），约束都像真站一样只看请求：
//   - 读请求头限时：认证前每条请求流从收流起 preAuthHeaderTimeout 内要读完请求头，
//     超时只拒这条流（H3_REQUEST_INCOMPLETE，http3 读头失败的原有处理），连接不动；
//   - 空闲关连接：未认证的连接没有在途请求持续 preAuthIdleTimeout 才关（H3_NO_ERROR）。
//     有请求在途、伪装站正常在服务的连接不关，与连接活了多久无关；
//   - 认证前同时在途的请求（读请求头到响应结束）至多 preAuthMaxInflight 条，多出的流
//     收流时当场以 H3_REQUEST_REJECTED 拒掉（客户端可重试），不起 goroutine；
//   - 认证前 HEADERS 帧声明的长度至多 preAuthMaxHeaderBytes，超出的流以
//     H3_EXCESSIVE_LOAD 拒掉，不按声明长度分配。
//
// 于是单条未认证连接的占用有上界（至多 32 条在途请求的 goroutine 与 32×32KB 请求头），
// 只发半个请求头的流活不过读头限时，之后没有在途请求、空闲到点连接被关。认证之后的
// 流不受这些约束。
const (
	// DefaultPreAuthHeaderTimeout 与内核入站握手、读请求头的 10 秒（inboundHandshakeTimeout）同一口径。
	DefaultPreAuthHeaderTimeout = 10 * time.Second
	// DefaultPreAuthIdleTimeout 取 nginx 的缺省 keepalive_timeout 75 秒：nginx 的
	// HTTP/3 连接在没有在途请求时起这个计时，有请求到达就停，到点以 H3_NO_ERROR 关
	// （src/http/v3/ngx_http_v3_request.c 的 ngx_http_v3_init 与
	// ngx_http_v3_cleanup_connection，缺省值见 src/http/ngx_http_core_module.c 的
	// keepalive_timeout 75000）。Caddy 的同类设置 idle_timeout 缺省 5 分钟
	// （modules/caddyhttp/app.go defaultIdleTimeout，交给 quic-go 的
	// http3.Server.IdleTimeout，语义相同）。
	DefaultPreAuthIdleTimeout = 75 * time.Second
	// preAuthMaxInflight：hy2 客户端认证前只发一个请求；浏览器访问伪装站同时在途
	// 的请求一般十几条。
	preAuthMaxInflight = 32
	// preAuthMaxHeaderBytes：hy2 认证请求头不到 1KB（含随机填充）；常见 Web 服务器的
	// 请求头上限在 8–64KB（nginx 缺省 4×8KB）。
	preAuthMaxHeaderBytes = 32 << 10
)

func (s *Service[U]) handleConnection(connection *quic.Conn) {
	session := &serverSession[U]{
		Service:  s,
		ctx:      s.ctx,
		quicConn: connection,
		connDone: make(chan struct{}),
		link:     &connLink{conn: connection},
		udp:      newUDPTable(),
	}
	// HY3：连接结束时退出会话组（组里还有别的成员就不收尾 UDP 会话）、停 FEC 补发计时。
	defer func() {
		session.closeUDPSessions()
		if session.link.fec != nil {
			session.link.fec.Close()
		}
	}()
	// 连接结束（含认证后断开）时把这条连接从每用户预算里摘掉，剩下的连接重新平分。
	if s.brutalBudget != nil {
		defer func() {
			if session.brutalMember != nil {
				s.brutalBudget.leave(session.brutalUser, session.brutalMember, s.brutalCapBPS)
			}
		}()
	}
	// masque 要在 SETTINGS 里声明 H3_DATAGRAM，否则标准客户端不发数据报。
	hconn, err := (&http3.Server{Handler: session, EnableDatagrams: s.masqueDatagrams()}).NewRawServerConn(connection)
	if err != nil {
		_ = connection.CloseWithError(0, "")
		return
	}
	// 握手完成时没有在途请求，空闲计时从这里起。
	session.preAuthIdle = time.AfterFunc(s.preAuthIdleTimeout, session.onPreAuthIdle)
	defer session.preAuthIdle.Stop()
	go func() {
		for {
			str, err := connection.AcceptUniStream(context.Background())
			if err != nil {
				return
			}
			go hconn.HandleUnidirectionalStream(str)
		}
	}()
	for {
		str, err := connection.AcceptStream(context.Background())
		if err != nil {
			break
		}
		preAuth := !session.authenticated.Load()
		if preAuth {
			if !session.beginPreAuthRequest() {
				rejectStream(str, http3.ErrCodeRequestRejected)
				continue
			}
			// 在 begin 之后登记：流已结束时回调立即执行，也排在停空闲计时之后。
			context.AfterFunc(str.Context(), session.endPreAuthRequest)
			_ = str.SetReadDeadline(time.Now().Add(s.preAuthHeaderTimeout))
		}
		go session.serveStream(hconn, str, preAuth)
	}
	_ = connection.CloseWithError(0, "")
}

// beginPreAuthRequest 给一条认证前的请求流占在途名额，满了返回 false。在途从 0 变 1
// 时停掉空闲计时。
func (s *serverSession[U]) beginPreAuthRequest() bool {
	s.preAuthAccess.Lock()
	defer s.preAuthAccess.Unlock()
	if s.preAuthInflight >= preAuthMaxInflight {
		return false
	}
	s.preAuthInflight++
	if s.preAuthInflight == 1 {
		s.preAuthIdle.Stop()
	}
	return true
}

// endPreAuthRequest 在认证前的请求流结束（响应写完或流被拒）时归还名额；在途回到
// 0 且仍未认证时重新起空闲计时。
func (s *serverSession[U]) endPreAuthRequest() {
	s.preAuthAccess.Lock()
	defer s.preAuthAccess.Unlock()
	s.preAuthInflight--
	if s.preAuthInflight == 0 && !s.authenticated.Load() {
		s.preAuthIdle.Reset(s.preAuthIdleTimeout)
	}
}

// onPreAuthIdle 是空闲计时到点：仍未认证且没有在途请求才关连接（计时器与收流并发时
// 可能多触发一次，这里再核一遍）。
func (s *serverSession[U]) onPreAuthIdle() {
	s.preAuthAccess.Lock()
	idle := s.preAuthInflight == 0
	s.preAuthAccess.Unlock()
	if idle && !s.authenticated.Load() {
		_ = s.quicConn.CloseWithError(0, "")
	}
}

// serveStream 是 http3 handleConn 里每条双向流那一段：先看帧类型，hy2 的 TCP 请求
// 由 dispatchStream 接走，其余按 HTTP/3 请求交给 http3。认证前到达的 HEADERS 先
// 核声明长度。
func (s *serverSession[U]) serveStream(hconn *http3.RawServerConn, str *quic.Stream, preAuth bool) {
	frameType, err := quicvarint.Peek(str)
	if err == nil && preAuth && frameType == frameTypeHeaders {
		length, peekErr := peekFrameLength(str)
		switch {
		case peekErr != nil:
			rejectStream(str, http3.ErrCodeRequestIncomplete)
			return
		case length > preAuthMaxHeaderBytes:
			rejectStream(str, http3.ErrCodeExcessiveLoad)
			return
		}
	}
	handled, dispatchErr := s.dispatchStream(http3.FrameType(frameType), str, err, preAuth)
	if dispatchErr != nil {
		rejectStream(str, http3.ErrCodeRequestIncomplete)
		return
	}
	if handled {
		return
	}
	hconn.HandleRequestStream(str)
}

// frameTypeHeaders 是 HTTP/3 HEADERS 帧的类型（RFC 9114 7.2.2）。
const frameTypeHeaders = 0x01

// peekFrameLength 不消费地读出流上第一个帧的长度字段（类型 varint 之后的 varint）。
func peekFrameLength(str *quic.Stream) (uint64, error) {
	var b [16]byte
	if _, err := str.Peek(b[:1]); err != nil {
		return 0, err
	}
	typeLen := 1 << (b[0] >> 6)
	if _, err := str.Peek(b[:typeLen+1]); err != nil {
		return 0, err
	}
	lengthLen := 1 << (b[typeLen] >> 6)
	if _, err := str.Peek(b[:typeLen+lengthLen]); err != nil {
		return 0, err
	}
	length, _, err := quicvarint.Parse(b[typeLen : typeLen+lengthLen])
	return length, err
}

func rejectStream(str *quic.Stream, code http3.ErrCode) {
	str.CancelRead(quic.StreamErrorCode(code))
	str.CancelWrite(quic.StreamErrorCode(code))
}

type serverSession[U comparable] struct {
	*Service[U]
	ctx        context.Context
	quicConn   *quic.Conn
	connAccess sync.Mutex
	connDone   chan struct{}
	connErr    error
	// authenticated 在 connAccess 内由 false 置 true，且只置一次；authUser 在它之前
	// 写好，读侧先 Load 到 true 再读 authUser（Pandora 改动：并发 /auth 不再改身份）。
	authenticated atomic.Bool
	authUser      U
	// masque 表示这条连接经 CONNECT-UDP 认证（与 authenticated 同在 connAccess 内置）。
	masque bool
	// preAuthAccess 保护 preAuthInflight 与 preAuthIdle 的启停（Pandora 改动）：
	// preAuthInflight 是认证前同时在途的请求流数，见 preAuthMaxInflight；preAuthIdle
	// 是未认证连接的空闲计时，见 preAuthIdleTimeout。
	preAuthAccess   sync.Mutex
	preAuthInflight int
	preAuthIdle     *time.Timer
	// udp 是这条连接的 UDP 会话表；并进 HY3 会话组后换成组的那份（Pandora 改动，hy3_link.go）。
	udp *udpTable
	// link 是这条连接的 DATAGRAM 出口；fecDec 是协商了 HY3 fec 时的上行收端，只在
	// loopMessages 里用；mp 是所在的会话组。三者都在认证时定下、之后不变。
	link   *connLink
	fecDec *hy3wire.FECDecoder
	mp     *mpGroup[U]
	// destCache 只在 loopMessages 里用（Pandora 改动）。
	destCache destinationCache
	// brutalUser / brutalMember 是这条连接在每用户带宽预算里的登记（Pandora 改动，
	// brutal_budget.go）；没走 Brutal 或没配 cap 时为 nil。
	brutalUser   U
	brutalMember *brutalMember
}

func (s *serverSession[U]) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 请求头已读完：撤掉认证前读请求头的限时，请求体与响应不受它约束（Pandora 改动）。
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	if s.masqueMode != MASQUEOff && hy3wire.IsMASQUERequest(r) {
		s.serveMASQUE(w, r)
		return
	}
	// masque 专用节点不接 hy2 认证，按伪装站处理。
	if s.masqueMode != MASQUEOnly && r.Method == http.MethodPost && r.Host == protocol.URLHost && r.URL.Path == protocol.URLPath {
		// 认证在 connAccess 内判定并只成功一次（Pandora 改动）：上游无同步，同一连接上
		// 并发两次 /auth 会把 authUser 来回改（流量记到另一个用户）并起两个 loopMessages
		// （destCache 只许单协程）。已认证之后的 /auth 照旧回 OK，但不改身份。
		request := protocol.AuthRequestFromHeader(r.Header)
		// 客户端能力位只作协商，不认识的名称自动忽略；老客户端不发这个头，
		// 交集为 0，与 HY2 行为一致。
		clientCaps := hy3wire.ParseCaps(r.Header.Get(hy3wire.HeaderCaps))
		s.connAccess.Lock()
		if s.authenticated.Load() {
			s.connAccess.Unlock()
			protocol.AuthResponseToHeader(w.Header(), protocol.AuthResponse{
				UDPEnabled: !s.udpDisabled,
				Rx:         s.receiveBPS,
				RxAuto:     s.receiveBPS == 0 && s.ignoreClientBandwidth,
			})
			writeHY3Headers(w.Header(), clientCaps&s.serverCaps, s.receiveBPS, s.serverCaps)
			w.WriteHeader(protocol.StatusAuthOK)
			return
		}
		s.userAccess.RLock()
		user, loaded := s.userMap[request.Auth]
		s.userAccess.RUnlock()
		if !loaded {
			s.connAccess.Unlock()
			s.masqueradeHandler.ServeHTTP(w, r)
			return
		}
		s.authUser = user
		s.authenticated.Store(true)
		s.connAccess.Unlock()
		s.notifyFallbackAuthenticated(user)
		var rxAuto bool
		if s.receiveBPS > 0 && s.ignoreClientBandwidth && request.Rx == 0 {
			s.logger.Debug("process connection from ", r.RemoteAddr, ": BBR disabled by server")
			s.masqueradeHandler.ServeHTTP(w, r)
			return
		} else if !(s.receiveBPS == 0 && s.ignoreClientBandwidth) && request.Rx > 0 {
			rx := request.Rx
			if s.sendBPS > 0 && rx > s.sendBPS {
				rx = s.sendBPS
			}
			// 服务端策略上限：客户端声明只作提示，防虚报。与
			// ignore_client_bandwidth 的互斥在 kernel 校验层。
			if s.brutalCapBPS > 0 && rx > s.brutalCapBPS {
				rx = s.brutalCapBPS
			}
			// 每用户预算：cap 按该用户的连接数平分，多开一条大家的份额一起缩。
			// 没有它时上面那一步只是每连接上限，同一用户开 N 条就是 N 倍。
			if s.brutalBudget != nil {
				member := &brutalMember{conn: s.quicConn, base: rx, debug: s.brutalDebug, logger: s.logger}
				s.brutalUser = s.authUser
				s.brutalMember = member
				rx = s.brutalBudget.join(s.authUser, member, s.brutalCapBPS)
			}
			s.quicConn.SetCongestionControl(hyCC.NewBrutalSender(rx, s.brutalDebug, s.logger))
			if s.adaptiveBrutal {
				ctrl := newBrutalController(s.quicConn, rx, s.brutalMinBPS,
					s.brutalProbeInterval, s.brutalDebug, s.logger)
				if s.brutalMember != nil {
					s.brutalMember.attach(ctrl)
				}
				go ctrl.run(s.ctx, s.quicConn.Context())
			}
		} else {
			timeFunc := ntp.TimeFuncFromContext(s.ctx)
			if timeFunc == nil {
				timeFunc = time.Now
			}
			s.quicConn.SetCongestionControl(congestion_meta2.NewBbrSender(
				congestion_meta2.DefaultClock{TimeFunc: timeFunc},
				congestion.ByteCount(s.quicConn.Config().InitialPacketSize),
				congestion.ByteCount(congestion_meta1.InitialCongestionWindow),
			))
			rxAuto = true
		}
		protocol.AuthResponseToHeader(w.Header(), protocol.AuthResponse{
			UDPEnabled: !s.udpDisabled,
			Rx:         s.receiveBPS,
			RxAuto:     rxAuto,
		})
		writeHY3Headers(w.Header(), clientCaps&s.serverCaps, s.receiveBPS, s.serverCaps)
		if err := s.negotiateHY3(w.Header(), r.Header, clientCaps&s.serverCaps); err != nil {
			s.logger.Error(E.Cause(err, "negotiate hy3"))
		}
		w.WriteHeader(protocol.StatusAuthOK)
		if s.ctx.Done() != nil {
			go func() {
				select {
				case <-s.ctx.Done():
					s.closeWithError(s.ctx.Err())
				case <-s.connDone:
				}
			}()
		}
		if !s.udpDisabled {
			go s.loopMessages()
		}
	} else {
		s.masqueradeHandler.ServeHTTP(w, r)
	}
}

func (s *serverSession[U]) dispatchStream(frameType http3.FrameType, stream *quic.Stream, err error, preAuth bool) (bool, error) {
	if !s.authenticated.Load() || err != nil {
		return false, nil
	}
	if frameType != protocol.FrameTypeTCPRequest {
		return false, nil
	}
	if preAuth {
		// 收流时还没认证、现在已认证的 TCP 请求：撤掉读请求头的限时（Pandora 改动）。
		_ = stream.SetReadDeadline(time.Time{})
	}
	_, err = quicvarint.Read(quicvarint.NewReader(stream))
	if err != nil {
		s.logger.Error(E.Cause(err, "seek frame type"))
		return true, nil
	}
	go func() {
		hErr := s.handleStream(stream)
		if hErr != nil {
			stream.CancelRead(0)
			stream.Close()
			s.logger.Error(E.Cause(hErr, "handle stream request"))
		}
	}()
	return true, nil
}

func (s *serverSession[U]) handleStream(stream *quic.Stream) error {
	destinationString, err := protocol.ReadTCPRequest(stream)
	if err != nil {
		return E.New("read TCP request")
	}
	s.handler.NewConnectionEx(auth.ContextWithUser(s.ctx, s.authUser), &serverConn{Stream: stream}, M.SocksaddrFromNet(s.quicConn.RemoteAddr()).Unwrap(), M.ParseSocksaddr(destinationString).Unwrap(), nil)
	return nil
}

func (s *serverSession[U]) closeWithError(err error) {
	s.connAccess.Lock()
	defer s.connAccess.Unlock()
	select {
	case <-s.connDone:
		return
	default:
		s.connErr = err
		close(s.connDone)
	}
	if E.IsClosedOrCanceled(err) {
		s.logger.Debug(E.Cause(err, "connection failed"))
	} else {
		s.logger.Error(E.Cause(err, "connection failed"))
	}
	_ = s.quicConn.CloseWithError(0, "")
	s.closeUDPSessions()
}

// closeUDPSessions 在连接断开时关掉挂在它上面的全部 UDP 会话（Pandora 改动）。
// 会话的 ctx 派生自服务而不是这条连接，上游不关的话要等 udpTimeout（缺省 5 分钟）
// 空闲才收尾：期间一直占着上游 socket、转发 goroutine、在线设备与每用户会话名额，
// 客户端早已断开却仍按在线上报。
//
// 在 HY3 会话组里时只退出组：组里还有别的成员，会话照常（下行改走别的成员），最后
// 一个成员走了才关。连接结束时会调两次（closeWithError 与 handleConnection 收尾），
// 两次都安全。
func (s *serverSession[U]) closeUDPSessions() {
	if s.mp != nil && !s.mpGroups.leave(s.mp, s) {
		return
	}
	s.udp.closeAll()
}

type serverConn struct {
	*quic.Stream
	responseWritten bool
}

func (c *serverConn) HandshakeFailure(err error) error {
	if c.responseWritten {
		return os.ErrInvalid
	}
	c.responseWritten = true
	buffer := protocol.WriteTCPResponse(false, err.Error(), nil)
	defer buffer.Release()
	return common.Error(c.Stream.Write(buffer.Bytes()))
}

func (c *serverConn) HandshakeSuccess() error {
	if c.responseWritten {
		return nil
	}
	c.responseWritten = true
	buffer := protocol.WriteTCPResponse(true, "", nil)
	defer buffer.Release()
	return common.Error(c.Stream.Write(buffer.Bytes()))
}

func (c *serverConn) Read(p []byte) (n int, err error) {
	n, err = c.Stream.Read(p)
	if errors.Is(err, io.EOF) {
		return n, io.EOF
	}
	return n, qtls.WrapError(err)
}

func (c *serverConn) Write(p []byte) (n int, err error) {
	if !c.responseWritten {
		c.responseWritten = true
		buffer := protocol.WriteTCPResponse(true, "", p)
		defer buffer.Release()
		_, err = c.Stream.Write(buffer.Bytes())
		if err != nil {
			return 0, qtls.WrapError(err)
		}
		return len(p), nil
	}
	n, err = c.Stream.Write(p)
	return n, qtls.WrapError(err)
}

func (c *serverConn) LocalAddr() net.Addr {
	return M.Socksaddr{}
}

func (c *serverConn) RemoteAddr() net.Addr {
	return M.Socksaddr{}
}

func (c *serverConn) Close() error {
	c.Stream.CancelRead(0)
	err := c.Stream.Close()
	// 上游 7db04f8d：quic-go 的 Stream.Close 解不开被流控卡住的 Write，过去的写截止可以；
	// 已缓冲的数据与 FIN 不受影响。
	c.Stream.SetWriteDeadline(time.Now())
	return err
}

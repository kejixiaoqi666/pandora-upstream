// Package channel 是节点通道的 WebSocket 与 HTTPS 传输层（与 grpc 包同层，都只调 wire 与 service，不碰数据库）。
//
// 一个 TLS 监听（channel.node.addr，缺省 :9444）上按路径分：
//   - GET  /pandora/node/v1/ws/session  WebSocket 会话。帧内再跑一层 TLS 1.3 + 客户端证书（内层 mTLS），
//     外层 TLS 可以是面板直连，也可以是 CDN 终结的；鉴权与配置文档都在内层，CDN 只见密文。
//   - GET  /pandora/node/v1/ws/enroll   WebSocket 接入。内层只有服务端 TLS，节点按 CA 指纹钉住内层证书，经 CDN 也能接入。
//   - POST /pandora/node/v1/enroll      HTTPS 接入（外层 TLS，不要求客户端证书，直连）。
//   - POST /pandora/node/v1/poll/{open,send,recv,close}  HTTPS 长轮询会话（外层 mTLS，直连）。
//
// 会话消息用 nodeapi/framing 的帧：长度前缀的 protobuf，结束时一帧状态码（对应 gRPC 的 status + trailer）。
// 业务都在 wire.Driver 与 node service 里；这里只做握手、取证书、帧的读写与错误翻译。
package channel

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/module/node/wire"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
)

// 路径。节点端 pdnd/panel/transport_*.go 与 release/acceptancepanel 按同样的字面量实现，改了一起改。
const (
	PathWSSession  = "/pandora/node/v1/ws/session"
	PathWSEnroll   = "/pandora/node/v1/ws/enroll"
	PathEnroll     = "/pandora/node/v1/enroll"
	PathPollOpen   = "/pandora/node/v1/poll/open"
	PathPollSend   = "/pandora/node/v1/poll/send"
	PathPollRecv   = "/pandora/node/v1/poll/recv"
	PathPollClose  = "/pandora/node/v1/poll/close"
	HeaderSession  = "X-Pandora-Session"
	contentFrames  = "application/x-pandora-frames"
	handshakeLimit = 10 * time.Second
)

// Options 是装配参数（与 grpc.Options 同形）。
type Options struct {
	Addr       string // 监听地址（channel.node.addr）
	PublicHost string // 服务端证书 SAN（grpc.node.public_host），必填
	// ExtraHosts 返回另外要进证书 SAN 的主机（后台设的通信域名）；每次握手都会问，要便宜；可为 nil
	ExtraHosts func() []string
	CA         wire.CertAuthority
	Service    *service.Service
	// Limiter 为 nil 时接入不限流（只给测试用）
	Limiter *ratelimit.Limiter
	// EnrollPerMinute 是每个来源 IP 每分钟的接入次数上限，0 用 10
	EnrollPerMinute int
	Logger          *zap.Logger
}

// Server 是 WebSocket 与 HTTPS 通道的服务端。
type Server struct {
	srv   *http.Server
	addr  string
	log   *zap.Logger
	outer *tls.Config
	inner *tls.Config // WebSocket 内层：要求客户端证书
	plain *tls.Config // WebSocket 接入的内层：只有服务端证书
	drv   *wire.Driver
	auth  wire.Authorizer
	enr   *wire.Enroll
	polls *pollTable
}

// NewServer 构造服务端（不监听）。
func NewServer(o Options) (*Server, error) {
	if o.PublicHost == "" {
		return nil, errors.New("node channel: public_host 为空")
	}
	if o.CA == nil {
		return nil, errors.New("node channel: CA 为空")
	}
	if o.Service == nil {
		return nil, errors.New("node channel: service 为空")
	}
	if o.Logger == nil {
		return nil, errors.New("node channel: logger 为空")
	}
	return newServer(o, o.Service, o.Service, wire.NewDriver(o.Service))
}

func newServer(o Options, enr wire.Enroller, auth wire.Authorizer, drv *wire.Driver) (*Server, error) {
	certs, err := wire.NewCertSource(o.CA, o.PublicHost, o.ExtraHosts, o.Logger)
	if err != nil {
		return nil, err
	}
	plain := wire.ServerTLS(o.CA, certs, false)
	plain.ClientAuth = tls.NoClientCert
	s := &Server{
		addr:  o.Addr,
		log:   o.Logger,
		outer: wire.ServerTLS(o.CA, certs, false),
		inner: wire.ServerTLS(o.CA, certs, true),
		plain: plain,
		drv:   drv,
		auth:  auth,
		enr:   wire.NewEnroll(enr, o.Limiter, o.EnrollPerMinute),
		polls: newPollTable(),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+PathWSSession, s.wsSession)
	mux.HandleFunc("GET "+PathWSEnroll, s.wsEnroll)
	mux.HandleFunc("POST "+PathEnroll, s.httpEnroll)
	mux.HandleFunc("POST "+PathPollOpen, s.pollOpen)
	mux.HandleFunc("POST "+PathPollSend, s.pollSend)
	mux.HandleFunc("POST "+PathPollRecv, s.pollRecv)
	mux.HandleFunc("POST "+PathPollClose, s.pollClose)
	s.srv = &http.Server{
		Handler:           s.withReqID(mux),
		TLSConfig:         s.outer,
		ReadHeaderTimeout: handshakeLimit,
		// 长轮询一次最长 pollWait，再留余量；WebSocket 劫持后不受这些影响
		ReadTimeout:  pollWait + 30*time.Second,
		WriteTimeout: pollWait + 30*time.Second,
		IdleTimeout:  2 * time.Minute,
		// 只走 HTTP/1.1：WebSocket 升级要它，长轮询也用不上 h2
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ErrorLog:     zap.NewStdLog(o.Logger.Named("node-channel-http")),
	}
	return s, nil
}

// withReqID 给每个请求的 ctx 放 req_id 与带 req_id 的 logger（取 X-Request-ID，没有就生成），回应头带上。
func (s *Server) withReqID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := reqid.Normalize(r.Header.Get(reqid.Header))
		w.Header().Set(reqid.Header, id)
		ctx := plog.WithReqID(r.Context(), s.log, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Serve 在 Addr 上监听并服务，直到 Shutdown；正常关闭返回 nil。
func (s *Server) Serve(ctx context.Context) error {
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.addr)
	if err != nil {
		return err
	}
	s.log.Info("节点 WebSocket / HTTPS 通道已监听", zap.String("addr", lis.Addr().String()))
	return s.ServeListener(lis)
}

// ServeListener 在给定监听上服务（测试用），直到 Shutdown；正常关闭返回 nil。
func (s *Server) ServeListener(lis net.Listener) error {
	go s.polls.janitor()
	err := s.srv.ServeTLS(lis, "", "")
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown 先结束全部长轮询会话（节点收到状态帧后重连），再优雅关 HTTP；ctx 到期就强关。
// WebSocket 连接是劫持的，不受 http.Server.Shutdown 管：由会话层 Sessions.Shutdown 先关会话，驱动返回后各自关连接。
func (s *Server) Shutdown(ctx context.Context) error {
	s.polls.closeAll(wire.Errorf(wire.CodeUnavailable, "面板正在停止"))
	err := s.srv.Shutdown(ctx)
	if err != nil {
		_ = s.srv.Close()
	}
	return err
}

// remoteIP 取对端 IP（取不到用 "unknown"）。
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || host == "" {
		if ip := net.ParseIP(r.RemoteAddr); ip != nil {
			return ip.String()
		}
		return "unknown"
	}
	return host
}

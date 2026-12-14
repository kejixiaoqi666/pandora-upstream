package xhttp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/kernel/transport/reality"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"time"

	realitytls "github.com/aegispanel/nodeagent/internal/reality"
	realityquic "github.com/aegispanel/nodeagent/internal/realityquic"
	realityhttp3 "github.com/aegispanel/nodeagent/internal/realityquic/http3"
	"github.com/apernet/quic-go"
	"github.com/apernet/quic-go/http3"
)

// RequestKind 是一次 XHTTP 请求在会话里扮演的角色，由 Server 按
// 节点配置的 mode 与请求形状判定，适配器只按它分派，不再自己看 mode。
type RequestKind uint8

const (
	// RequestDuplex：stream-one，请求体是上行、响应体是下行，一个请求就是一条连接。
	RequestDuplex RequestKind = iota
	// RequestDownlink：带会话、不带序号的 GET，承载该会话的下行（packet-up / stream-up 共用）。
	RequestDownlink
	// RequestPacket：带会话与序号的上行包（packet-up）。
	RequestPacket
	// RequestStreamUp：带会话、不带序号的上行流（stream-up），请求体持续送上行。
	RequestStreamUp
)

// Session is the H1 session boundary. The handler owns protocol
// decoding and may stream from Body to Writer; no xray transport object is
// involved.
type Session struct {
	ID      string
	Seq     string
	Kind    RequestKind
	Request *http.Request
	Body    io.ReadCloser
	Writer  http.ResponseWriter
	// Payload 是 packet-up 上行包的负载，已按 uplink_data_placement 从请求体、
	// 请求头或 Cookie 取好；其余请求类型为 nil。
	Payload []byte
}

type xhttpDuplexConn struct {
	ctx    context.Context
	body   io.ReadCloser
	writer http.ResponseWriter
}

func NewDuplexConn(ctx context.Context, body io.ReadCloser, writer http.ResponseWriter) net.Conn {
	return &xhttpDuplexConn{ctx: ctx, body: body, writer: writer}
}

func (c *xhttpDuplexConn) Read(p []byte) (int, error) {
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	default:
	}
	return c.body.Read(p)
}

func (c *xhttpDuplexConn) Write(p []byte) (int, error) {
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	default:
	}
	n, err := c.writer.Write(p)
	if flusher, ok := c.writer.(http.Flusher); ok {
		flusher.Flush()
	}
	return n, err
}

func (c *xhttpDuplexConn) Close() error                     { return c.body.Close() }
func (c *xhttpDuplexConn) LocalAddr() net.Addr              { return xhttpAddr("pandora-xhttp") }
func (c *xhttpDuplexConn) RemoteAddr() net.Addr             { return xhttpAddr("xhttp-client") }
func (c *xhttpDuplexConn) SetDeadline(time.Time) error      { return nil }
func (c *xhttpDuplexConn) SetReadDeadline(time.Time) error  { return nil }
func (c *xhttpDuplexConn) SetWriteDeadline(time.Time) error { return nil }

type xhttpAddr string

func (a xhttpAddr) Network() string { return "xhttp" }
func (a xhttpAddr) String() string  { return string(a) }

type Handler func(context.Context, Session) error

// Server is an HTTP/1.1 native session endpoint. HTTP/2 and HTTP/3 use
// the same ServeHTTP contract once their listener/ALPN front ends are added;
// they do not require a second protocol parser.
type Server struct {
	Config  Config
	Handler Handler
	// ObserveShortID 只给 ServeH3Reality 用：HTTP/3 REALITY 握手完成、客户端用的是专属 short_id
	// （ShortIds 里没有原值、后 4 字节带码）时调用，sni 是握手 SNI；为 nil 不记。不得阻塞或 panic。
	ObserveShortID func(local, remote net.Addr, sni string, shortID [8]byte)
}

// ServeHTTP 只回状态码、不写错误文本：Go 的错误文本是现成的指纹（Xray 只回状态
// 码，审查 X8）。
func (s Server) ServeHTTP(rw http.ResponseWriter, req *http.Request) {
	if req == nil || req.URL == nil {
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	if s.Handler == nil {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	// host、path 对不上：不带任何附加头的 404（Xray 在写 CORS 与填充之前就回）。
	if !base.RequestHostMatches(req.Host, s.Config.Host) || !s.Config.pathMatches(req.URL.Path) {
		rw.WriteHeader(http.StatusNotFound)
		return
	}
	s.Config.writeXrayResponseHeaders(rw.Header(), req)
	if req.Method == http.MethodOptions {
		rw.WriteHeader(http.StatusOK)
		return
	}
	kind, sessionID, seq, err := s.Config.classifyRequest(req)
	if err != nil {
		if err == errXHTTPMethodNotAllowed {
			rw.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	for key, value := range s.Config.Headers {
		if req.Header.Get(key) != value {
			rw.WriteHeader(http.StatusNotFound)
			return
		}
	}
	var payload []byte
	if kind == RequestPacket {
		// sc_max_each_post_bytes 只约束 packet-up 的单个上行包（与 Xray 一致）。
		// stream-one / stream-up 的请求体是整条连接的上行，套上它会把超过 1MB 的
		// 上传截断。
		if s.Config.MaxPost.To > 0 && req.ContentLength > int64(s.Config.MaxPost.To) {
			rw.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if payload, err = s.Config.uplinkPayload(req); err != nil {
			rw.WriteHeader(xhttpErrorStatus(err))
			return
		}
	}
	if req.ProtoMajor == 1 && (kind == RequestDuplex || kind == RequestStreamUp) {
		// HTTP/1.1 上边读请求体边写响应：不开全双工的话，响应头一冲出去请求体
		// 就读不动了（审查 X2）。
		_ = http.NewResponseController(rw).EnableFullDuplex()
	}
	w := &xhttpResponseWriter{ResponseWriter: rw}
	setXHTTPKindHeaders(w.Header(), kind, req)
	// 双工与下行先把响应头冲出去，客户端据此开始收下行；stream-up 等会话认下这条
	// 上行再回（冲突时回 409）；上行包等包收下再回 200。
	if kind == RequestDuplex || kind == RequestDownlink {
		w.Flush()
	}
	if err := s.Handler(req.Context(), Session{ID: sessionID, Seq: seq, Kind: kind, Request: req, Body: req.Body, Writer: w, Payload: payload}); err != nil && !w.wrote {
		w.WriteHeader(xhttpErrorStatus(err))
	}
}

// X-Padding 的长度范围，与 Xray 的 xPaddingBytes 缺省一致。
const xhttpPaddingMin, xhttpPaddingMax = 100, 1000

// xhttpPaddingSource 是最长的一份填充，按随机长度切片取用，不逐请求分配。
// 用 'X'：HPACK / QPACK 的哈夫曼表里它是 8 位码，压缩后线上长度不变。
var xhttpPaddingSource = strings.Repeat("X", xhttpPaddingMax)

// writeXrayResponseHeaders 照 Xray hub.go 给 host、path 校验通过之后的每个响应
// （含出错与 OPTIONS）写 CORS 头（Config.WriteResponseHeader）与随机长度的
// X-Padding（ApplyXPaddingToResponse，非 obfs 模式）。不这样做的话，挂 CDN 时
// CDN 一侧看到的响应头形状与 Xray 服务端不同，HTTP/2 HEADERS 帧长度也是固定的。
//
// 请求侧的填充校验（Xray 对不合法的 x_padding 回 400）刻意不做：sing-box
// 1.13 没有 XHTTP 客户端，无法确认三家现行客户端都会发合法填充，校验会让
// 现有客户端连不上。
func (c Config) writeXrayResponseHeaders(h http.Header, req *http.Request) {
	if origin := req.Header.Get("Origin"); origin != "" {
		h.Set("Access-Control-Allow-Origin", origin)
	} else {
		h.Set("Access-Control-Allow-Origin", "*")
	}
	if c.SessionPlacement == "cookie" || c.SeqPlacement == "cookie" || c.UplinkDataPlacement == "cookie" {
		h.Set("Access-Control-Allow-Credentials", "true")
	}
	if req.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", headerOr(req.Header.Get("Access-Control-Request-Method"), "*"))
		h.Set("Access-Control-Allow-Headers", headerOr(req.Header.Get("Access-Control-Request-Headers"), "*"))
	}
	h.Set("X-Padding", xhttpPaddingSource[:xhttpPaddingMin+rand.IntN(xhttpPaddingMax-xhttpPaddingMin+1)])
}

func headerOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// setXHTTPKindHeaders 按请求角色写 Xray 的缓冲与缓存头：
//   - 下行（GET 下行、stream-one）：X-Accel-Buffering: no（nginx / apache 不缓冲）、
//     Cache-Control: no-store、Content-Type: text/event-stream（中间盒按 SSE 处理、
//     不攒包；Xray 的 noSSEHeader 节点配置目前没有对应项，恒带）；
//   - stream-up：前两个；
//   - packet-up：请求体为空（数据放在请求头或 Cookie）时只带 Cache-Control:
//     no-store，没有请求体的方法默认会被缓存；
//   - 其余不设 Content-Type，与 Xray 一样由 net/http 按正文决定。
func setXHTTPKindHeaders(h http.Header, kind RequestKind, req *http.Request) {
	switch kind {
	case RequestDuplex, RequestDownlink:
		h.Set("X-Accel-Buffering", "no")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Type", "text/event-stream")
	case RequestStreamUp:
		h.Set("X-Accel-Buffering", "no")
		h.Set("Cache-Control", "no-store")
	case RequestPacket:
		if req.ContentLength == 0 {
			h.Set("Cache-Control", "no-store")
		}
	}
}

// xhttpErrorStatus 把会话出错映射成状态码（不带正文）。
func xhttpErrorStatus(err error) int {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, errXHTTPConflict):
		return http.StatusConflict
	case errors.Is(err, errXHTTPCapacity):
		return http.StatusServiceUnavailable
	case errors.As(err, &tooLarge), errors.Is(err, errXHTTPPayloadTooLarge):
		return http.StatusRequestEntityTooLarge
	default:
		return http.StatusBadRequest
	}
}

// xhttpResponseWriter 记下响应头是否已经发出：已发出时出错只能结束响应，不能再写状态码。
type xhttpResponseWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *xhttpResponseWriter) WriteHeader(code int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *xhttpResponseWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *xhttpResponseWriter) Flush() {
	w.wrote = true
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *xhttpResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ServeH3 starts the same Pandora-owned XHTTP handler on an HTTP/3/QUIC
// packet listener. The caller owns the packet listener and the returned
// server, and must provide a certificate-capable TLS configuration.
func (s Server) ServeH3(packet net.PacketConn, tlsConfig *tls.Config) (*http3.Server, error) {
	if packet == nil {
		return nil, fmt.Errorf("xhttp h3 packet listener 不能为空")
	}
	if s.Handler == nil {
		return nil, fmt.Errorf("xhttp handler 不能为空")
	}
	if tlsConfig == nil {
		return nil, fmt.Errorf("xhttp h3 TLS 配置不能为空")
	}
	server := &http3.Server{Handler: rejectH3RequestTrailers(s), TLSConfig: http3.ConfigureTLSConfig(tlsConfig), MaxHeaderBytes: s.Config.ServerMaxHeaderBytes}
	transport := &quic.Transport{Conn: packet, ConnectionIDGenerator: handoff.QUICIDs(packet, quic.ConnectionIDFromBytes)}
	ln, err := transport.ListenEarly(server.TLSConfig, &quic.Config{Allow0RTT: true})
	if err != nil {
		_ = transport.Close()
		return nil, err
	}
	go func() {
		defer transport.Close()
		_ = server.ServeListener(ln)
	}()
	return server, nil
}

// ServeH3Reality starts the Pandora-owned HTTP/3 front end with Pandora's
// REALITY QUIC handshake. The method is intentionally separate from ServeH3:
// a standard TLS Config is not wire-equivalent to REALITY and must never be
// silently substituted.
func (s Server) ServeH3Reality(packet net.PacketConn, spec reality.ServerConfig, dial reality.DialContext) (*realityhttp3.Server, error) {
	if packet == nil {
		return nil, fmt.Errorf("xhttp reality h3 packet listener cannot be nil")
	}
	if s.Handler == nil {
		return nil, fmt.Errorf("xhttp handler cannot be nil")
	}
	if err := reality.ValidateServerConfig(spec); err != nil {
		return nil, err
	}
	if dial == nil {
		// dest 只连公网、不连本机，同 reality.ListenOn 的缺省
		dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			return core.DialPublic(ctx, net.Dialer{}, network, address)
		}
	}
	tlsConfig := &realitytls.Config{
		DialContext: dial,
		Type:        "tcp",
		Dest:        spec.Dest,
		ServerNames: reality.CloneNames(spec.ServerNames),
		PrivateKey:  append([]byte(nil), spec.PrivateKey...),
		ShortIds:    reality.CloneShortIDs(spec.ShortIDs),
		ShortIdMark: true,
		MaxTimeDiff: spec.MaxTimeDiff,
		Xver:        spec.Xver,
	}
	server := &realityhttp3.Server{
		Handler:        rejectH3RequestTrailers(s),
		TLSConfig:      realityhttp3.ConfigureTLSConfig(tlsConfig),
		MaxHeaderBytes: s.Config.ServerMaxHeaderBytes,
	}
	if observe := s.ObserveShortID; observe != nil {
		plain := tlsConfig.ShortIds
		server.ConnContext = func(ctx context.Context, conn *realityquic.Conn) context.Context {
			go observeH3ShortID(conn, plain, observe)
			return ctx
		}
	}
	transport := &realityquic.Transport{Conn: packet, ConnectionIDGenerator: handoff.QUICIDs(packet, realityquic.ConnectionIDFromBytes)}
	ln, err := transport.ListenEarly(server.TLSConfig, &realityquic.Config{Allow0RTT: true})
	if err != nil {
		_ = transport.Close()
		return nil, err
	}
	go func() {
		defer transport.Close()
		_ = server.ServeListener(ln)
	}()
	return server, nil
}

// observeH3ShortID 等 QUIC 握手完成（0-RTT 监听器在握手完成前就交出连接），把专属 short_id 交给 observe；
// 普通 short_id、握手没完成就断的连接不报。每条连接一个短命 goroutine，连接结束即退出。
func observeH3ShortID(conn *realityquic.Conn, plain map[[8]byte]bool, observe func(local, remote net.Addr, sni string, shortID [8]byte)) {
	select {
	case <-conn.HandshakeComplete():
	case <-conn.Context().Done():
		return
	}
	state := conn.ConnectionState().TLS
	if !realitytls.ShortIdMarked(state.ClientShortId) || plain[state.ClientShortId] {
		return
	}
	observe(conn.LocalAddr(), conn.RemoteAddr(), state.ServerName, state.ClientShortId)
}

// errH3RequestTrailer：HTTP/3 请求在请求体之后带了 trailer。XHTTP 客户端不发请求
// trailer，按请求出错收尾。
var errH3RequestTrailer = errors.New("xhttp: http3 request trailers are not accepted")

// rejectH3RequestTrailers 给 HTTP/3 入站挡请求 trailer（GHSA-vvgj-x9jq-8cj9）。
// quic-go 的 http3 在请求体的 Read 里解 trailer，只按 HEADERS 帧的压缩长度
// （MaxHeaderBytes，即 server_max_header_bytes，缺省 8KB、可配到 1MB）设限，QPACK
// 静态表引用一字节就能解出约百字节；trailer 之后不发 FIN，处理器就一直卡在读请求体
// 上、连着解出来的 trailer 一起占着（缺省 8KB 时每条流约 150KB 常驻）。这里一读到
// trailer 就丢掉它、让 Read 报错，请求随之结束，管的是占多久。
//
// 管不了解码那一下占多大：guard 在 trailer 解完之后才看得到它。REALITY 走的
// realityquic fork 已移植上游 v0.59.1 的解码后上限，不受影响；普通 TLS 走的
// apernet/quic-go 模块在 v0.59 线上没有修复，缺省 8KB 时峰值小，但
// server_max_header_bytes 调到 1MB 时审查实测认证之前 16 条流 HeapInuse 峰值涨约
// 1.7GB（GC 后回到 1.4MB）。apernet 的 v0.60.0-mod-rename 起各分支带解码后上限，
// 升上去（DU3）才补得上。
//
// 依赖 http3 的两处内部行为（升 quic-go 时复核，见 pdnd-kernel-protocols 规则文件 XHTTP 一条）：
// 请求的 WithContext 发生在第一次读请求体之前，解 trailer 的闭包写的就是交给处理器的
// 这个 req；trailer 在 Read 里同步解码，那次 Read 返回 (0, nil) 时 req.Trailer 已经
// 填好。
//
// 入口先把请求头里声明的 Trailer（extractAnnouncedTrailers 填的 nil 值表）清掉：
// 之后 req.Trailer 非空就只能是 http3 解出了真的 trailer。
func rejectH3RequestTrailers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		req.Trailer = nil
		req.Body = &h3TrailerGuard{ReadCloser: req.Body, req: req}
		next.ServeHTTP(w, req)
	})
}

type h3TrailerGuard struct {
	io.ReadCloser
	req *http.Request
}

func (g *h3TrailerGuard) Read(p []byte) (int, error) {
	n, err := g.ReadCloser.Read(p)
	if g.req.Trailer != nil {
		g.req.Trailer = nil
		return n, errH3RequestTrailer
	}
	return n, err
}

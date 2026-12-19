package panel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"github.com/coder/websocket"
)

// frameHandshake 是帧通道里 TLS 握手与读第一帧的上限。
const frameHandshake = 10 * time.Second

// frameStream 把一条字节流（WebSocket 上的内层 TLS）当成会话流：发 SessionRequest 帧，收 SessionResponse 帧。
// 收到状态帧就是流结束：CodeReenroll 翻成 errReenrollRequired，其余原样当错误返回。
type frameStream struct {
	rw    io.ReadWriter
	close func() error
}

func (f *frameStream) Send(m *nodev1.SessionRequest) error { return framing.WriteMessage(f.rw, m) }

func (f *frameStream) Recv() (*nodev1.SessionResponse, error) {
	var m nodev1.SessionResponse
	if err := framing.Read(f.rw, &m); err != nil {
		return nil, statusError(err)
	}
	return &m, nil
}

func (f *frameStream) Close() error { return f.close() }

// statusError 把帧通道的结束状态翻成会话层认识的错误：Reenroll 对应 gRPC 的 PermissionDenied + trailer。
func statusError(err error) error {
	var st *framing.Status
	if errors.As(err, &st) && st.Code == framing.CodeReenroll {
		return fmt.Errorf("%w: %v", errReenrollRequired, err)
	}
	return err
}

// outerTLS 是 WebSocket / HTTPS 通道外层的 TLS 配置：直连时钉面板 CA 并出示客户端证书（HTTPS 长轮询靠它认身份）；
// 经 CDN 时按系统根验通信域名，不出示证书（CDN 看不懂，内层 mTLS 才是身份）。
func (s *Session) outerTLS(ch Channel, host string) *tls.Config {
	if ch.ViaCDN {
		return &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	}
	return s.o.Identity.ClientTLSConfig(host)
}

// httpClient 构造只连 addr 的 HTTP/1.1 客户端（WebSocket 升级与长轮询都用它）。
func (s *Session) httpClient(addr string, cfg *tls.Config) *http.Client {
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig:   cfg,
		ForceAttemptHTTP2: false,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return s.dial(ctx, addr)
		},
		// 每条流一个客户端，不留闲置连接
		DisableKeepAlives: true,
	}, CheckRedirect: noRedirect}
}

// noRedirect 让面板通道的 HTTP 客户端不跟随跳转：3xx 原样当响应交回，调用方按非 2xx 当失败处理。
// 跟随的话，CDN 或中间设备回的 307 / 308 会让请求体（接入令牌、会话帧）原样重发到它指定的路径。
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// wsTransport 是 WebSocket 通道：外层 wss，帧内再跑一层面板 CA 的 mTLS。
type wsTransport struct {
	s    *Session
	ch   Channel
	host string
}

func (t *wsTransport) Kind() Transport { return TransportWebSocket }
func (t *wsTransport) Address() string { return t.ch.Address }

// Open 完成外层升级与内层握手。内层 ServerName 用通道地址的主机：直连是面板主机，经 CDN 是通信域名，
// 面板的内层证书两者都带。
func (t *wsTransport) Open(ctx context.Context, requestID string) (wireStream, error) {
	hctx, cancel := context.WithTimeout(ctx, frameHandshake)
	defer cancel()
	hdr := http.Header{}
	hdr.Set("X-Request-ID", requestID)
	c, resp, err := websocket.Dial(hctx, "wss://"+t.ch.Address+pathWSSession, &websocket.DialOptions{
		HTTPClient: t.s.httpClient(t.ch.Address, t.s.outerTLS(t.ch, t.host)), HTTPHeader: hdr,
		CompressionMode: websocket.CompressionDisabled,
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("WebSocket 升级: %w", err)
	}
	c.SetReadLimit(framing.MaxFrame + 64)
	// NetConn 的 ctx 只管它内部读写的取消：连接的结束靠 Close
	nc := websocket.NetConn(context.Background(), c, websocket.MessageBinary)
	tc := tls.Client(nc, t.s.o.Identity.ClientTLSConfig(t.host))
	traceFrom(ctx).mark("内层 TLS")
	if err := tc.HandshakeContext(hctx); err != nil {
		_ = c.CloseNow()
		return nil, fmt.Errorf("WebSocket 内层 TLS 握手: %w", err)
	}
	// 流的 ctx 一结束就直接关掉底层连接：卡住的写（对端不收、窗口为零）不看 ctx，tls.Conn.Close 也会排在它后面等，
	// 只有这样单次建流的上限（session_handover.go）才能把卡在发 Hello 上的流结束掉、换下一条通道。
	stop := context.AfterFunc(ctx, func() { _ = c.CloseNow() })
	return &frameStream{rw: tc, close: func() error {
		stop()
		_ = tc.Close()
		return c.CloseNow()
	}}, nil
}

// Probe 只做外层 TLS 握手。
func (t *wsTransport) Probe(ctx context.Context) error {
	return t.s.probeTLS(ctx, t.ch.Address, t.s.outerTLS(t.ch, t.host))
}

// probeTLS 拨号、握手、断开。
func (s *Session) probeTLS(ctx context.Context, addr string, cfg *tls.Config) error {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	dial := s.o.Dialer
	if dial == nil {
		dial = func(ctx context.Context, a string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", a)
		}
	}
	raw, err := dial(pctx, addr)
	if err != nil {
		return err
	}
	tc := tls.Client(raw, cfg)
	defer tc.Close()
	return tc.HandshakeContext(pctx)
}

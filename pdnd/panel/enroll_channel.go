package panel

import (
	"bytes"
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
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

// 接入的三条路：gRPC（主）、HTTPS POST、WebSocket 内层 TLS。三条都按 CA 指纹钉住面板（pinnedTLSConfig），
// 令牌只在握手通过之后才发出。

// enrollGRPC 走 EnrollmentService.Enroll。
func enrollGRPC(ctx context.Context, o EnrollOptions, hostport, host, fp string, req *nodev1.EnrollRequest, timeout time.Duration) (*nodev1.EnrollResponse, error) {
	opts := []grpc.DialOption{grpc.WithTransportCredentials(credentials.NewTLS(pinnedTLSConfig(host, fp)))}
	if o.Dialer != nil {
		opts = append(opts, grpc.WithContextDialer(o.Dialer))
	}
	conn, err := grpc.NewClient("passthrough:///"+hostport, opts...)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return nodev1.NewEnrollmentServiceClient(conn).Enroll(rctx, req)
}

// enrollDialer 是接入时的拨号函数（测试注入或系统拨号）。
func enrollDialer(o EnrollOptions) Dialer {
	if o.Dialer != nil {
		return o.Dialer
	}
	return func(ctx context.Context, a string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", a)
	}
}

// enrollChannel 经一条备用通道接入。
func enrollChannel(ctx context.Context, o EnrollOptions, ch Channel, fp string, req *nodev1.EnrollRequest, timeout time.Duration) (*nodev1.EnrollResponse, error) {
	hostport, host, err := PanelHost(ch.Address)
	if err != nil {
		return nil, err
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body bytes.Buffer
	if err := framing.WriteMessage(&body, req); err != nil {
		return nil, err
	}
	switch ch.Kind {
	case TransportHTTPS:
		return enrollHTTPS(rctx, enrollDialer(o), hostport, pinnedTLSConfig(host, fp), body.Bytes())
	case TransportWebSocket:
		outer := pinnedTLSConfig(host, fp)
		if ch.ViaCDN {
			outer = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
		}
		return enrollWS(rctx, enrollDialer(o), hostport, outer, pinnedTLSConfig(host, fp), body.Bytes())
	default:
		return nil, fmt.Errorf("通道 %q 不能用来接入", ch.Kind)
	}
}

// enrollUnreachable 报告一次接入失败是不是「连不上」：拨号或 TLS 握手失败、超时、面板答 Unavailable，或中间设备
// 回了不带状态帧的 HTTP 错误。只有这种才换下一条通道再试；面板明确的回答（令牌无效、请求不合法、限频、内部错误）
// 换条路问的还是同一个面板，结论不会变，再试只会把令牌多发一遍。
func enrollUnreachable(err error) bool {
	var st *framing.Status
	if errors.As(err, &st) {
		return st.Code == framing.CodeUnavailable || st.Code == framing.CodeDeadline
	}
	if s, ok := status.FromError(err); ok {
		return s.Code() == codes.Unavailable || s.Code() == codes.DeadlineExceeded
	}
	return true
}

func enrollHTTPClient(dial Dialer, hostport string, cfg *tls.Config) *http.Client {
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: cfg, ForceAttemptHTTP2: false, DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx, hostport) },
	}, CheckRedirect: noRedirect}
}

// enrollHTTPS：POST 一帧 EnrollRequest，回一帧 EnrollResponse 或状态帧。
func enrollHTTPS(ctx context.Context, dial Dialer, hostport string, cfg *tls.Config, body []byte) (*nodev1.EnrollResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+hostport+pathEnroll, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentFrames)
	cli := enrollHTTPClient(dial, hostport, cfg)
	defer cli.CloseIdleConnections()
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readEnrollResponse(io.LimitReader(resp.Body, framing.MaxFrame+16), resp.StatusCode)
}

// enrollWS：WebSocket 升级后在帧内跑一层只验面板的 TLS（内层钉 CA 指纹），一帧请求、一帧响应。
func enrollWS(ctx context.Context, dial Dialer, hostport string, outer, inner *tls.Config, body []byte) (*nodev1.EnrollResponse, error) {
	cli := enrollHTTPClient(dial, hostport, outer)
	defer cli.CloseIdleConnections()
	c, resp, err := websocket.Dial(ctx, "wss://"+hostport+pathWSEnroll, &websocket.DialOptions{
		HTTPClient: cli, CompressionMode: websocket.CompressionDisabled,
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("WebSocket 升级: %w", err)
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(framing.MaxFrame + 64)
	tc := tls.Client(websocket.NetConn(ctx, c, websocket.MessageBinary), inner)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("内层 TLS 握手: %w", err)
	}
	defer tc.Close()
	if _, err := tc.Write(body); err != nil {
		return nil, err
	}
	return readEnrollResponse(tc, http.StatusOK)
}

// readEnrollResponse 读一帧：消息帧是响应；状态帧（面板拒绝）当错误。
func readEnrollResponse(r io.Reader, httpStatus int) (*nodev1.EnrollResponse, error) {
	var res nodev1.EnrollResponse
	err := framing.Read(r, &res)
	var st *framing.Status
	switch {
	case errors.As(err, &st):
		return nil, fmt.Errorf("面板拒绝接入: %w", st)
	case err != nil && httpStatus != http.StatusOK:
		return nil, fmt.Errorf("HTTP %d", httpStatus)
	case err != nil:
		return nil, err
	}
	return &res, nil
}

package channel

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/wire"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// frameStream 把一条字节流当成会话流：节点发 SessionRequest 帧，面板发 SessionResponse 帧（wire.Stream）。
// 节点发状态帧表示它要结束，这里当作读错误交给驱动。
type frameStream struct {
	rw io.ReadWriter
}

func (f *frameStream) Send(m *nodev1.SessionResponse) error { return framing.WriteMessage(f.rw, m) }

func (f *frameStream) Recv() (*nodev1.SessionRequest, error) {
	var m nodev1.SessionRequest
	if err := framing.Read(f.rw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// acceptWS 完成 WebSocket 握手并把它包成 net.Conn（二进制消息 = 字节流）。节点不是浏览器，不查 Origin。
func acceptWS(w http.ResponseWriter, r *http.Request) (*websocket.Conn, net.Conn, error) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // 不是给浏览器用的，Origin 没有意义
		CompressionMode:    websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, nil, err
	}
	c.SetReadLimit(framing.MaxFrame + 64)
	// 这里的 ctx 只管 NetConn 内部的读写；连接的结束靠对端关闭或 Close
	return c, websocket.NetConn(context.Background(), c, websocket.MessageBinary), nil
}

// innerHandshake 在 WebSocket 流上完成内层 TLS 握手（限时）。
func innerHandshake(ctx context.Context, nc net.Conn, cfg *tls.Config) (*tls.Conn, error) {
	tc := tls.Server(nc, cfg)
	hctx, cancel := context.WithTimeout(ctx, handshakeLimit)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		_ = tc.Close()
		return nil, err
	}
	return tc, nil
}

// wsSession 处理一条 WebSocket 会话：握手 → 内层 mTLS → 鉴权 → 驱动 → 状态帧 → 关闭。
func (s *Server) wsSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	log := plog.From(ctx)
	c, nc, err := acceptWS(w, r)
	if err != nil {
		log.Info("WebSocket 握手失败", zap.Error(err))
		return
	}
	defer func() { _ = c.CloseNow() }()

	tc, err := innerHandshake(ctx, nc, s.inner)
	if err != nil {
		log.Info("WebSocket 内层 TLS 握手失败", zap.Error(err))
		return
	}
	defer tc.Close()

	cs := tc.ConnectionState()
	actx, aerr := wire.AuthorizeTLS(ctx, s.auth, &cs)
	if aerr != nil {
		s.finishStream(tc, aerr)
		return
	}
	// 请求的 ctx 在劫持后不再随连接断开而取消：会话的结束靠 Recv 出错（节点断开）或会话层 Done
	runErr := s.drv.Run(actx, &frameStream{rw: tc}, nodev1.Transport_TRANSPORT_WEBSOCKET)
	s.finishStream(tc, wire.AsError(runErr))
	_ = c.Close(websocket.StatusNormalClosure, "")
}

// finishStream 把结束原因写成状态帧（写不进去也不要紧，对端多半已经断了），限时 2 秒。
func (s *Server) finishStream(tc *tls.Conn, e *wire.Error) {
	_ = tc.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = framing.WriteStatus(tc, e.Code, e.Msg)
}

// wsEnroll 处理 WebSocket 接入：内层只有服务端 TLS（节点按 CA 指纹钉住它），一帧请求、一帧响应或状态。
func (s *Server) wsEnroll(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	log := plog.From(ctx)
	c, nc, err := acceptWS(w, r)
	if err != nil {
		log.Info("WebSocket 握手失败", zap.Error(err))
		return
	}
	defer func() { _ = c.CloseNow() }()
	tc, err := innerHandshake(ctx, nc, s.plain)
	if err != nil {
		log.Info("WebSocket 接入内层 TLS 握手失败", zap.Error(err))
		return
	}
	defer tc.Close()

	_ = tc.SetReadDeadline(time.Now().Add(handshakeLimit))
	var req nodev1.EnrollRequest
	if err := framing.Read(tc, &req); err != nil {
		var st *framing.Status
		if !errors.As(err, &st) {
			log.Info("WebSocket 接入读请求失败", zap.Error(err))
		}
		return
	}
	_ = tc.SetReadDeadline(time.Time{})
	// 经 CDN 接入时对端是 CDN 边缘：只拿来限流与审计，不回填服务器地址（链式落地会拿公网地址去连）
	res, err := s.enr.Do(ctx, &req, remoteIP(r), true)
	if err != nil {
		s.finishStream(tc, wire.AsError(err))
		return
	}
	_ = tc.SetWriteDeadline(time.Now().Add(handshakeLimit))
	if err := framing.WriteMessage(tc, res); err != nil {
		log.Info("WebSocket 接入写响应失败", zap.Error(err))
		return
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

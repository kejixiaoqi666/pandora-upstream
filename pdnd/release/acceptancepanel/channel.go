package main

// WebSocket 与 HTTPS 长轮询通道，按面板 channel 包的契约独立实现（不 import 节点代码）：
// 同一个 TLS 监听按路径分；WebSocket 会话在帧内再跑一层本 CA 的 mTLS；长轮询直接用外层 mTLS。
// 帧格式（1 字节种类 + 4 字节大端长度 + protobuf；状态帧 2 字节码 + 原因）用共享的 nodeapi/framing。

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"github.com/coder/websocket"
)

const (
	pathWSSession = "/pandora/node/v1/ws/session"
	pathWSEnroll  = "/pandora/node/v1/ws/enroll"
	pathEnroll    = "/pandora/node/v1/enroll"
	pathPollOpen  = "/pandora/node/v1/poll/open"
	pathPollSend  = "/pandora/node/v1/poll/send"
	pathPollRecv  = "/pandora/node/v1/poll/recv"
	pathPollClose = "/pandora/node/v1/poll/close"
	headerSession = "X-Pandora-Session"
	contentFrames = "application/x-pandora-frames"
	pollWait      = 25 * time.Second
	pollIdle      = 60 * time.Second
	frameCanceled = uint16(8)
	frameDenied   = uint16(11)
)

// frameBidi 把内层 TLS 连接包成 sessionStream。
type frameBidi struct{ rw io.ReadWriter }

func (b *frameBidi) Send(m *nodev1.SessionResponse) error { return framing.WriteMessage(b.rw, m) }
func (b *frameBidi) Recv() (*nodev1.SessionRequest, error) {
	var m nodev1.SessionRequest
	if err := framing.Read(b.rw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// pollBidi 是一条长轮询会话：HTTP 处理器搬运，session 经 Send / Recv 收发。
type pollBidi struct {
	in       chan *nodev1.SessionRequest
	out      chan *nodev1.SessionResponse
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	result   error
	lastSeen time.Time
}

func (p *pollBidi) Send(m *nodev1.SessionResponse) error {
	select {
	case p.out <- m:
		return nil
	case <-p.done:
		return io.EOF
	}
}

func (p *pollBidi) Recv() (*nodev1.SessionRequest, error) {
	select {
	case m := <-p.in:
		return m, nil
	case <-p.done:
		return nil, io.EOF
	}
}

func (p *pollBidi) finish(err error) {
	p.once.Do(func() {
		p.mu.Lock()
		p.result = err
		p.mu.Unlock()
		close(p.done)
	})
}

type channelServer struct {
	p     *fakePanel
	inner *tls.Config
	plain *tls.Config
	mu    sync.Mutex
	polls map[string]*pollBidi
}

// serveChannel 在 lis 上起通道服务（外层 TLS 用面板证书、客户端证书可选）。
func (p *fakePanel) serveChannel(lis net.Listener, host string) error {
	outer, err := p.pki.tlsConfig(host)
	if err != nil {
		return err
	}
	inner, err := p.pki.tlsConfig(host)
	if err != nil {
		return err
	}
	inner.ClientAuth = tls.RequireAndVerifyClientCert
	plain, err := p.pki.tlsConfig(host)
	if err != nil {
		return err
	}
	plain.ClientAuth = tls.NoClientCert
	cs := &channelServer{p: p, inner: inner, plain: plain, polls: map[string]*pollBidi{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathWSSession, cs.wsSession)
	mux.HandleFunc("GET "+pathWSEnroll, cs.wsEnroll)
	mux.HandleFunc("POST "+pathEnroll, cs.httpEnroll)
	mux.HandleFunc("POST "+pathPollOpen, cs.pollOpen)
	mux.HandleFunc("POST "+pathPollSend, cs.pollSend)
	mux.HandleFunc("POST "+pathPollRecv, cs.pollRecv)
	mux.HandleFunc("POST "+pathPollClose, cs.pollClose)
	go cs.janitor()
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	return srv.Serve(tls.NewListener(lis, outer))
}

// statusOf 把 session 的结束原因译成状态帧的码与原因。
func statusOf(err error) (uint16, string) {
	var se *sessionError
	switch {
	case err == nil:
		return frameCanceled, "会话结束"
	case errors.As(err, &se):
		return se.frameCode, se.msg
	default:
		return frameCanceled, err.Error()
	}
}

func (cs *channelServer) accept(w http.ResponseWriter, r *http.Request, cfg *tls.Config) (*websocket.Conn, *tls.Conn, bool) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return nil, nil, false
	}
	c.SetReadLimit(framing.MaxFrame + 64)
	tc := tls.Server(websocket.NetConn(context.Background(), c, websocket.MessageBinary), cfg)
	hctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		_ = c.CloseNow()
		return nil, nil, false
	}
	return c, tc, true
}

// wsSession：内层 mTLS 认节点，然后跑与 gRPC 同一套会话，结束写状态帧。
func (cs *channelServer) wsSession(w http.ResponseWriter, r *http.Request) {
	c, tc, ok := cs.accept(w, r, cs.inner)
	if !ok {
		return
	}
	defer func() { _ = c.CloseNow() }()
	defer tc.Close()
	state := tc.ConnectionState()
	err := cs.p.session(&frameBidi{rw: tc}, r.Header.Get("X-Request-ID"), cs.p.certOK(&state))
	code, reason := statusOf(err)
	_ = tc.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = framing.WriteStatus(tc, framing.Code(code), reason)
}

// wsEnroll：内层只有服务端 TLS，一帧请求、一帧响应。
func (cs *channelServer) wsEnroll(w http.ResponseWriter, r *http.Request) {
	c, tc, ok := cs.accept(w, r, cs.plain)
	if !ok {
		return
	}
	defer func() { _ = c.CloseNow() }()
	defer tc.Close()
	var req nodev1.EnrollRequest
	if err := framing.Read(tc, &req); err != nil {
		return
	}
	res, err := cs.p.Enroll(r.Context(), &req)
	if err != nil {
		_ = framing.WriteStatus(tc, framing.Code(frameDenied), err.Error())
		return
	}
	_ = framing.WriteMessage(tc, res)
}

// httpEnroll：POST 一帧，回一帧；被拒 403 + 状态帧。
func (cs *channelServer) httpEnroll(w http.ResponseWriter, r *http.Request) {
	var req nodev1.EnrollRequest
	if err := framing.Read(io.LimitReader(r.Body, framing.MaxFrame+16), &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", contentFrames)
	res, err := cs.p.Enroll(r.Context(), &req)
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		_ = framing.WriteStatus(w, framing.Code(frameDenied), err.Error())
		return
	}
	_ = framing.WriteMessage(w, res)
}

// authorize 按外层 mTLS 认节点；不过就 401 + 状态帧。
func (cs *channelServer) authorize(w http.ResponseWriter, r *http.Request) bool {
	if cs.p.certOK(r.TLS) {
		return true
	}
	w.Header().Set("Content-Type", contentFrames)
	w.WriteHeader(http.StatusUnauthorized)
	_ = framing.WriteStatus(w, framing.Code(frameUnauthenticated), "需要面板签发的客户端证书")
	return false
}

func (cs *channelServer) lookup(w http.ResponseWriter, r *http.Request) *pollBidi {
	cs.mu.Lock()
	p := cs.polls[r.Header.Get(headerSession)]
	cs.mu.Unlock()
	if p == nil {
		w.Header().Set("Content-Type", contentFrames)
		w.WriteHeader(http.StatusNotFound)
		_ = framing.WriteStatus(w, framing.Code(frameCanceled), "会话不存在，请重新建流")
		return nil
	}
	p.mu.Lock()
	p.lastSeen = time.Now()
	p.mu.Unlock()
	return p
}

func (cs *channelServer) pollOpen(w http.ResponseWriter, r *http.Request) {
	if !cs.authorize(w, r) {
		return
	}
	var hello nodev1.SessionRequest
	if err := framing.Read(io.LimitReader(r.Body, framing.MaxFrame+16), &hello); err != nil || hello.GetHello() == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p := &pollBidi{in: make(chan *nodev1.SessionRequest, 256), out: make(chan *nodev1.SessionResponse, 256), done: make(chan struct{}), lastSeen: time.Now()}
	p.in <- &hello
	id := fmt.Sprintf("%d-%d", time.Now().UnixNano(), len(cs.polls))
	cs.mu.Lock()
	cs.polls[id] = p
	cs.mu.Unlock()
	reqID := r.Header.Get("X-Request-ID")
	go func() { p.finish(cs.p.session(p, reqID, true)) }()
	w.Header().Set(headerSession, id)
	w.Header().Set("Content-Type", contentFrames)
	w.WriteHeader(http.StatusOK)
}

func (cs *channelServer) pollSend(w http.ResponseWriter, r *http.Request) {
	if !cs.authorize(w, r) {
		return
	}
	p := cs.lookup(w, r)
	if p == nil {
		return
	}
	body := io.LimitReader(r.Body, 8<<20)
	for {
		var m nodev1.SessionRequest
		if err := framing.Read(body, &m); err != nil {
			break
		}
		select {
		case p.in <- &m:
		case <-p.done:
		}
	}
	w.Header().Set("Content-Type", contentFrames)
	w.WriteHeader(http.StatusOK)
}

// pollRecv 等下行：有消息就一次写出攒着的；会话结束写剩余消息加状态帧；最长挂 pollWait。
func (cs *channelServer) pollRecv(w http.ResponseWriter, r *http.Request) {
	if !cs.authorize(w, r) {
		return
	}
	p := cs.lookup(w, r)
	if p == nil {
		return
	}
	w.Header().Set("Content-Type", contentFrames)
	drain := func() {
		for {
			select {
			case m := <-p.out:
				_ = framing.WriteMessage(w, m)
				continue
			default:
			}
			return
		}
	}
	timer := time.NewTimer(pollWait)
	defer timer.Stop()
	select {
	case m := <-p.out:
		w.WriteHeader(http.StatusOK)
		_ = framing.WriteMessage(w, m)
		drain()
	case <-p.done:
		w.WriteHeader(http.StatusOK)
		drain()
		p.mu.Lock()
		err := p.result
		p.mu.Unlock()
		code, reason := statusOf(err)
		_ = framing.WriteStatus(w, framing.Code(code), reason)
		cs.mu.Lock()
		delete(cs.polls, r.Header.Get(headerSession))
		cs.mu.Unlock()
	case <-timer.C:
		w.WriteHeader(http.StatusOK)
	case <-r.Context().Done():
	}
}

func (cs *channelServer) pollClose(w http.ResponseWriter, r *http.Request) {
	if !cs.authorize(w, r) {
		return
	}
	p := cs.lookup(w, r)
	if p == nil {
		return
	}
	p.finish(nil)
	cs.mu.Lock()
	delete(cs.polls, r.Header.Get(headerSession))
	cs.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// janitor 每 10 秒把超过 pollIdle 没来轮询的会话按断开关掉。
func (cs *channelServer) janitor() {
	for range time.Tick(10 * time.Second) {
		cs.mu.Lock()
		for id, p := range cs.polls {
			p.mu.Lock()
			idle := time.Since(p.lastSeen) > pollIdle
			p.mu.Unlock()
			if idle {
				p.finish(nil)
				delete(cs.polls, id)
			}
		}
		cs.mu.Unlock()
	}
}

// certOK：带了本 CA 签的客户端证书（TLS 层已验链），且 URI SAN 是本服务器。
func (p *fakePanel) certOK(cs *tls.ConnectionState) bool {
	if cs == nil || len(cs.VerifiedChains) == 0 || len(cs.PeerCertificates) == 0 {
		return false
	}
	want := "spiffe://pandora/server/" + p.serverID
	for _, u := range cs.PeerCertificates[0].URIs {
		if u.String() == want {
			return true
		}
	}
	return false
}

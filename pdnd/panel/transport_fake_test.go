package panel

// 假的 WebSocket / HTTPS 长轮询面板：按面板 channel 包的契约实现（路径、帧、内层 mTLS、状态帧），
// 与 fakeControl 共用建流脚本，用来测节点端三种通道互备。

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"github.com/coder/websocket"
)

// 测试里三条通道的地址：拨号函数按地址分发到对应的假面板。
const (
	testGRPCAddr    = "127.0.0.1:9443"
	testChannelAddr = "127.0.0.1:9444"
)

// routeDialer 按地址分发：gRPC 地址给 bufconn，通道地址给真监听；grpcDown 为真时 gRPC 拨号直接失败。
type routeDialer struct {
	grpc     Dialer
	channel  net.Addr
	mu       sync.Mutex
	grpcDown bool
}

func (d *routeDialer) setGRPCDown(down bool) {
	d.mu.Lock()
	d.grpcDown = down
	d.mu.Unlock()
}

func (d *routeDialer) dial(ctx context.Context, addr string) (net.Conn, error) {
	switch addr {
	case testGRPCAddr:
		d.mu.Lock()
		down := d.grpcDown
		d.mu.Unlock()
		if down {
			return nil, errors.New("模拟 9443 被封")
		}
		return d.grpc(ctx, addr)
	case testChannelAddr:
		if d.channel == nil {
			return nil, errors.New("没有假通道服务")
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", d.channel.String())
	default:
		return nil, errors.New("不认识的地址 " + addr)
	}
}

// frameBidi 把内层 TLS 连接包成 fakeBidi。
type frameBidi struct{ rw io.ReadWriter }

func (b *frameBidi) Send(m *nodev1.SessionResponse) error { return framing.WriteMessage(b.rw, m) }
func (b *frameBidi) Recv() (*nodev1.SessionRequest, error) {
	var m nodev1.SessionRequest
	if err := framing.Read(b.rw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// pollBidi 是假长轮询会话：Recv 从上行队列取，Send 进下行队列。
type pollBidi struct {
	in     chan *nodev1.SessionRequest
	out    chan *nodev1.SessionResponse
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	result error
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

// fakeChannel 是假的通道服务：一个 TLS 监听，WebSocket 会话 + 长轮询 + 两种接入。
type fakeChannel struct {
	t      *testing.T
	fc     *fakeControl
	inner  *tls.Config
	plain  *tls.Config
	enroll func(*nodev1.EnrollRequest) (*nodev1.EnrollResponse, *framing.Status)
	reject *framing.Status // 非空时每条 WebSocket 会话握手后直接回这个状态帧
	// dropOpens 是还要掐断的长轮询 open 个数：不回响应直接断连接，客户端拿到 EOF（面板重启时就是这样）
	dropOpens atomic.Int32
	mu        sync.Mutex
	polls     map[string]*pollBidi
	pollSeq   int
}

// startFakeChannel 起假通道服务，返回它的监听地址。
func startFakeChannel(t *testing.T, pki *testPKI, fc *fakeControl) (*fakeChannel, net.Addr) {
	t.Helper()
	outer := pki.serverTLS(t, "127.0.0.1")
	inner := pki.serverTLS(t, "127.0.0.1")
	inner.ClientAuth = tls.RequireAndVerifyClientCert
	plain := pki.serverTLS(t, "127.0.0.1")
	plain.ClientAuth = tls.NoClientCert
	ch := &fakeChannel{t: t, fc: fc, inner: inner, plain: plain, polls: map[string]*pollBidi{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathWSSession, ch.wsSession)
	mux.HandleFunc("GET "+pathWSEnroll, ch.wsEnroll)
	mux.HandleFunc("POST "+pathEnroll, ch.httpEnroll)
	mux.HandleFunc("POST "+pathPollOpen, ch.pollOpen)
	mux.HandleFunc("POST "+pathPollSend, ch.pollSend)
	mux.HandleFunc("POST "+pathPollRecv, ch.pollRecv)
	mux.HandleFunc("POST "+pathPollClose, ch.pollClose)
	lis, err := tls.Listen("tcp", "127.0.0.1:0", outer)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ch, lis.Addr()
}

func (ch *fakeChannel) accept(w http.ResponseWriter, r *http.Request, cfg *tls.Config) (*websocket.Conn, *tls.Conn, bool) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return nil, nil, false
	}
	c.SetReadLimit(framing.MaxFrame + 64)
	tc := tls.Server(websocket.NetConn(context.Background(), c, websocket.MessageBinary), cfg)
	hctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		_ = c.CloseNow()
		return nil, nil, false
	}
	return c, tc, true
}

func (ch *fakeChannel) wsSession(w http.ResponseWriter, r *http.Request) {
	c, tc, ok := ch.accept(w, r, ch.inner)
	if !ok {
		return
	}
	defer func() { _ = c.CloseNow() }()
	defer tc.Close()
	if ch.reject != nil {
		_ = framing.WriteStatus(tc, ch.reject.Code, ch.reject.Reason)
		return
	}
	serial := tc.ConnectionState().PeerCertificates[0].SerialNumber.String()
	err := ch.fc.serve(&frameBidi{rw: tc}, r.Header.Get("X-Request-ID"), serial)
	code, reason := framing.CodeCanceled, "会话结束"
	if err != nil {
		code, reason = framing.CodeInternal, err.Error()
	}
	_ = tc.SetWriteDeadline(time.Now().Add(time.Second))
	_ = framing.WriteStatus(tc, code, reason)
}

func (ch *fakeChannel) wsEnroll(w http.ResponseWriter, r *http.Request) {
	c, tc, ok := ch.accept(w, r, ch.plain)
	if !ok {
		return
	}
	defer func() { _ = c.CloseNow() }()
	defer tc.Close()
	var req nodev1.EnrollRequest
	if err := framing.Read(tc, &req); err != nil {
		return
	}
	res, st := ch.enroll(&req)
	if st != nil {
		_ = framing.WriteStatus(tc, st.Code, st.Reason)
		return
	}
	_ = framing.WriteMessage(tc, res)
}

func (ch *fakeChannel) httpEnroll(w http.ResponseWriter, r *http.Request) {
	var req nodev1.EnrollRequest
	if err := framing.Read(r.Body, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	res, st := ch.enroll(&req)
	w.Header().Set("Content-Type", contentFrames)
	if st != nil {
		w.WriteHeader(http.StatusForbidden)
		_ = framing.WriteStatus(w, st.Code, st.Reason)
		return
	}
	_ = framing.WriteMessage(w, res)
}

func (ch *fakeChannel) lookup(w http.ResponseWriter, r *http.Request) *pollBidi {
	ch.mu.Lock()
	p := ch.polls[r.Header.Get(headerSession)]
	ch.mu.Unlock()
	if p == nil {
		w.Header().Set("Content-Type", contentFrames)
		w.WriteHeader(http.StatusNotFound)
		_ = framing.WriteStatus(w, framing.CodeCanceled, "会话不存在")
	}
	return p
}

func (ch *fakeChannel) pollOpen(w http.ResponseWriter, r *http.Request) {
	if ch.dropOpens.Add(-1) >= 0 {
		panic(http.ErrAbortHandler)
	}
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var hello nodev1.SessionRequest
	if err := framing.Read(r.Body, &hello); err != nil || hello.GetHello() == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p := &pollBidi{in: make(chan *nodev1.SessionRequest, 64), out: make(chan *nodev1.SessionResponse, 64), done: make(chan struct{})}
	p.in <- &hello
	ch.mu.Lock()
	ch.pollSeq++
	id := "poll-" + string(rune('a'+ch.pollSeq%26))
	ch.polls[id] = p
	ch.mu.Unlock()
	serial := r.TLS.PeerCertificates[0].SerialNumber.String()
	reqID := r.Header.Get("X-Request-ID")
	go func() { p.finish(ch.fc.serve(p, reqID, serial)) }()
	w.Header().Set(headerSession, id)
	w.WriteHeader(http.StatusOK)
}

func (ch *fakeChannel) pollSend(w http.ResponseWriter, r *http.Request) {
	p := ch.lookup(w, r)
	if p == nil {
		return
	}
	for {
		var m nodev1.SessionRequest
		if err := framing.Read(r.Body, &m); err != nil {
			break
		}
		select {
		case p.in <- &m:
		case <-p.done:
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (ch *fakeChannel) pollRecv(w http.ResponseWriter, r *http.Request) {
	p := ch.lookup(w, r)
	if p == nil {
		return
	}
	w.Header().Set("Content-Type", contentFrames)
	select {
	case m := <-p.out:
		w.WriteHeader(http.StatusOK)
		_ = framing.WriteMessage(w, m)
		for {
			select {
			case m := <-p.out:
				_ = framing.WriteMessage(w, m)
				continue
			default:
			}
			return
		}
	case <-p.done:
		w.WriteHeader(http.StatusOK)
		for {
			select {
			case m := <-p.out:
				_ = framing.WriteMessage(w, m)
				continue
			default:
			}
			break
		}
		p.mu.Lock()
		err := p.result
		p.mu.Unlock()
		code, reason := framing.CodeCanceled, "会话结束"
		if err != nil {
			code, reason = framing.CodeInternal, err.Error()
		}
		_ = framing.WriteStatus(w, code, reason)
	case <-time.After(2 * time.Second):
		w.WriteHeader(http.StatusOK)
	case <-r.Context().Done():
	}
}

func (ch *fakeChannel) pollClose(w http.ResponseWriter, r *http.Request) {
	p := ch.lookup(w, r)
	if p == nil {
		return
	}
	p.finish(nil)
	ch.mu.Lock()
	delete(ch.polls, r.Header.Get(headerSession))
	ch.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// newMultiFixture 起 gRPC 假面板与假通道服务，返回会话与路由拨号器（可随时把 gRPC 封掉）。
func newMultiFixture(t *testing.T, pki *testPKI, id *Identity, fc *fakeControl, mut func(*SessionOptions)) (*Session, *routeDialer, *fakeChannel) {
	t.Helper()
	ch, addr := startFakeChannel(t, pki, fc)
	rd := &routeDialer{grpc: startFakeGRPC(t, pki.serverTLS(t, "127.0.0.1"), nil, fc), channel: addr}
	s, _, _ := newSessionFixture(t, pki, id, fc, func(o *SessionOptions) {
		o.Dialer = rd.dial
		o.Channels = []Channel{{Kind: TransportWebSocket, Address: testChannelAddr}, {Kind: TransportHTTPS, Address: testChannelAddr}}
		if mut != nil {
			mut(o)
		}
	})
	return s, rd, ch
}

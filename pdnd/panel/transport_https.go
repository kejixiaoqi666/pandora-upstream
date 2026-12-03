package panel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

const (
	// pollRecvLimit 是一次 recv 请求的上限：面板最长挂 25 秒，再留网络余量。
	pollRecvLimit = 40 * time.Second
	// pollSendLimit 是 open / send / close 一次请求的上限。
	pollSendLimit = 15 * time.Second
	// pollBodyMax 是一次响应体能读的上限（面板一次 recv 最多 64 帧）。
	pollBodyMax = 64*framing.MaxFrame + 4096
)

// httpsTransport 是 HTTPS 长轮询通道：外层 mTLS 直连面板（不经 CDN），open 带 Hello 换会话号，
// send 上行一帧一请求，recv 挂着等下行。
type httpsTransport struct {
	s    *Session
	ch   Channel
	host string
}

func (t *httpsTransport) Kind() Transport { return TransportHTTPS }
func (t *httpsTransport) Address() string { return t.ch.Address }

// Open 不发请求：第一次 Send（Hello）才 open，面板的 open 要把 Hello 放在请求体里。
func (t *httpsTransport) Open(ctx context.Context, requestID string) (wireStream, error) {
	sctx, cancel := context.WithCancel(ctx)
	return &pollStream{
		t: t, ctx: sctx, cancel: cancel, requestID: requestID,
		client: t.s.httpClient(t.ch.Address, t.s.o.Identity.ClientTLSConfig(t.host)),
	}, nil
}

func (t *httpsTransport) Probe(ctx context.Context) error {
	return t.s.probeTLS(ctx, t.ch.Address, t.s.o.Identity.ClientTLSConfig(t.host))
}

// pollStream 是一条长轮询会话。Send 在会话 goroutine、Recv 在收包 goroutine，各自发自己的请求。
type pollStream struct {
	t         *httpsTransport
	ctx       context.Context
	cancel    context.CancelFunc
	requestID string
	client    *http.Client

	mu        sync.Mutex
	sessionID string

	// 只在 Recv 的 goroutine 里用：攒下的下行消息与会话结束原因
	buf []*nodev1.SessionResponse
	end error
}

func (p *pollStream) url(path string) string { return "https://" + p.t.ch.Address + path }

// post 发一次请求，返回响应；非 2xx 时把状态帧（或 HTTP 状态）翻成错误。
func (p *pollStream) post(ctx context.Context, path string, body []byte, limit time.Duration) (*http.Response, error) {
	rctx, cancel := context.WithTimeout(ctx, limit)
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, p.url(path), bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Content-Type", contentFrames)
	req.Header.Set("X-Request-ID", p.requestID)
	p.mu.Lock()
	sid := p.sessionID
	p.mu.Unlock()
	if sid != "" {
		req.Header.Set(headerSession, sid)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	// 响应体读完或 Close 时取消请求 ctx
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, httpStatusError(resp)
	}
	return resp, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error { b.cancel(); return b.ReadCloser.Close() }

// httpStatusError 把非 2xx 响应翻成错误：响应体里有状态帧就用它（Reenroll 翻成 errReenrollRequired）。
func httpStatusError(resp *http.Response) error {
	var m nodev1.SessionResponse
	err := framing.Read(io.LimitReader(resp.Body, 4096), &m)
	var st *framing.Status
	if errors.As(err, &st) {
		return statusError(fmt.Errorf("HTTP %d: %w", resp.StatusCode, st))
	}
	if resp.Header.Get("X-Pandora-Reenroll") == "required" {
		return fmt.Errorf("%w: HTTP %d", errReenrollRequired, resp.StatusCode)
	}
	return fmt.Errorf("HTTP %d", resp.StatusCode)
}

// Send 发一条上行。第一条必须是 Hello：它作为 open 的请求体，换回会话号。
func (p *pollStream) Send(m *nodev1.SessionRequest) error {
	var body bytes.Buffer
	if err := framing.WriteMessage(&body, m); err != nil {
		return err
	}
	p.mu.Lock()
	opened := p.sessionID != ""
	p.mu.Unlock()
	if !opened {
		if m.GetHello() == nil {
			return errors.New("长轮询的第一条消息必须是 Hello")
		}
		resp, err := p.post(p.ctx, pathPollOpen, body.Bytes(), pollSendLimit)
		if err != nil {
			return fmt.Errorf("长轮询 open: %w", err)
		}
		resp.Body.Close()
		sid := resp.Header.Get(headerSession)
		if sid == "" {
			return errors.New("长轮询 open 没有返回会话号")
		}
		p.mu.Lock()
		p.sessionID = sid
		p.mu.Unlock()
		return nil
	}
	resp, err := p.post(p.ctx, pathPollSend, body.Bytes(), pollSendLimit)
	if err != nil {
		return fmt.Errorf("长轮询 send: %w", err)
	}
	resp.Body.Close()
	return nil
}

// Recv 取下一条下行：攒下的先给；没有就发 recv 挂着等（空体是面板到时了，再挂一次）；
// 响应里带状态帧说明会话结束，剩余消息发完后返回结束原因。
func (p *pollStream) Recv() (*nodev1.SessionResponse, error) {
	for {
		if len(p.buf) > 0 {
			m := p.buf[0]
			p.buf = p.buf[1:]
			return m, nil
		}
		if p.end != nil {
			return nil, p.end
		}
		if p.ctx.Err() != nil {
			return nil, p.ctx.Err()
		}
		p.mu.Lock()
		opened := p.sessionID != ""
		p.mu.Unlock()
		if !opened {
			// 收包 goroutine 在 Hello 发成之后才起，走到这里只可能是 open 失败后 helloSendError 再读一次：
			// 没有会话就没有可读的，回 EOF 让它报 open 的原错误。不能等会话号——它永远不会来，
			// 而 p.ctx 要等 runStream 返回才取消，等下去就是死锁（11-13 面板重启后一台节点因此再没连回）。
			return nil, io.EOF
		}
		resp, err := p.post(p.ctx, pathPollRecv, nil, pollRecvLimit)
		if err != nil {
			return nil, fmt.Errorf("长轮询 recv: %w", err)
		}
		p.end = p.readFrames(io.LimitReader(resp.Body, pollBodyMax))
		resp.Body.Close()
	}
}

// readFrames 把一次响应体里的帧全读进 buf；状态帧（流结束）翻成错误返回，读到 EOF 返回 nil。
func (p *pollStream) readFrames(r io.Reader) error {
	for {
		var m nodev1.SessionResponse
		err := framing.Read(r, &m)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return statusError(err)
		}
		p.buf = append(p.buf, &m)
	}
}

// Close 尽力通知面板关会话（短时限、不管结果），再取消在途请求。
func (p *pollStream) Close() error {
	p.mu.Lock()
	sid := p.sessionID
	p.mu.Unlock()
	if sid != "" && p.ctx.Err() == nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), 3*time.Second)
		if resp, err := p.post(cctx, pathPollClose, nil, 3*time.Second); err == nil {
			resp.Body.Close()
		}
		cancel()
	}
	p.cancel()
	p.client.CloseIdleConnections()
	return nil
}

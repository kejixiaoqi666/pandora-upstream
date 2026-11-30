package channel

// HTTPS 长轮询会话：open 带 Hello 建会话，send 批量上行，recv 最长挂 pollWait 等下行，close 主动结束。
// 每个请求都要外层 mTLS，且证书里的 server_id 必须是开这条会话的那台。节点超过 pollIdle 没来轮询，会话按断开处理。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/wire"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

const (
	// pollWait 是 recv 一次最多挂多久。
	pollWait = 25 * time.Second
	// pollIdle 是节点多久没来 recv 就算断开（一次 recv 最长 25 秒，留两次机会）。
	pollIdle = 60 * time.Second
	// pollInbound 是待驱动处理的上行队列长度；pollOutbound 是待节点取走的下行队列长度。
	pollInbound  = 256
	pollOutbound = 256
	// pollBodyLimit 是一次 send 的请求体上限；pollRecvMax 是一次 recv 最多带几帧。
	pollBodyLimit = 8 << 20
	pollRecvMax   = 64
)

// pollSession 是一条长轮询会话的两端：驱动经 Stream 接口收发，HTTP 处理器经队列搬运。
type pollSession struct {
	id       string
	serverID uuid.UUID
	// instanceID 是建会话那台机器的实例号：一台服务器可以有多台机器，会话只认建它的那一台
	instanceID uuid.UUID
	in         chan *nodev1.SessionRequest
	out        chan *nodev1.SessionResponse
	done       chan struct{} // 驱动结束（result 已写）
	closed     chan struct{} // 任一方要求结束（驱动的 Recv / Send 随之返回）
	once       sync.Once
	cancel     context.CancelFunc

	mu       sync.Mutex
	result   *wire.Error
	lastSeen time.Time
	// delivered 为真表示状态帧已经交给节点，会话可从表里删掉
	delivered bool
}

// errPollClosed 是会话被关后驱动 Recv / Send 得到的错误。
var errPollClosed = errors.New("长轮询会话已关闭")

// Recv 给驱动：取节点发来的下一条；会话关了返回错误。
func (p *pollSession) Recv() (*nodev1.SessionRequest, error) {
	select {
	case m := <-p.in:
		return m, nil
	case <-p.closed:
		return nil, errPollClosed
	}
}

// Send 给驱动：排进待节点取走的队列；会话关了返回错误。队列满说明节点很久不来取，等到它来或会话被清理。
func (p *pollSession) Send(m *nodev1.SessionResponse) error {
	select {
	case p.out <- m:
		return nil
	case <-p.closed:
		return errPollClosed
	}
}

// close 让驱动的 Recv / Send 返回（幂等）。
func (p *pollSession) close() { p.once.Do(func() { close(p.closed); p.cancel() }) }

func (p *pollSession) touch(now time.Time) {
	p.mu.Lock()
	p.lastSeen = now
	p.mu.Unlock()
}

// pollTable 是本进程里的长轮询会话登记表。
type pollTable struct {
	mu   sync.Mutex
	byID map[string]*pollSession
	stop chan struct{}
}

func newPollTable() *pollTable {
	return &pollTable{byID: map[string]*pollSession{}, stop: make(chan struct{})}
}

func (t *pollTable) add(p *pollSession) {
	t.mu.Lock()
	t.byID[p.id] = p
	t.mu.Unlock()
}

func (t *pollTable) get(id string) *pollSession {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.byID[id]
}

func (t *pollTable) remove(id string) {
	t.mu.Lock()
	delete(t.byID, id)
	t.mu.Unlock()
}

// closeAll 结束全部会话（停机）：驱动随之返回并把 reason 作为结束原因留给下一次 recv；清理 goroutine 也停。
func (t *pollTable) closeAll(reason *wire.Error) {
	t.mu.Lock()
	all := make([]*pollSession, 0, len(t.byID))
	for _, p := range t.byID {
		all = append(all, p)
	}
	select {
	case <-t.stop:
	default:
		close(t.stop)
	}
	t.mu.Unlock()
	for _, p := range all {
		p.mu.Lock()
		if p.result == nil {
			p.result = reason
		}
		p.mu.Unlock()
		p.close()
	}
}

// janitor 每 10 秒清一次：节点超过 pollIdle 没来的会话按断开关掉；状态帧已交付的从表里删。Shutdown 时经 stop 结束。
func (t *pollTable) janitor() {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-t.stop:
			return
		case <-tick.C:
		}
		t.sweep(time.Now())
	}
}

// sweep 做一轮清理（janitor 的一拍，测试可直接调）。
func (t *pollTable) sweep(now time.Time) {
	t.mu.Lock()
	var stale []*pollSession
	for id, p := range t.byID {
		p.mu.Lock()
		idle := now.Sub(p.lastSeen) > pollIdle
		gone := p.delivered
		p.mu.Unlock()
		if gone {
			delete(t.byID, id)
			continue
		}
		if idle {
			stale = append(stale, p)
			delete(t.byID, id)
		}
	}
	t.mu.Unlock()
	for _, p := range stale {
		p.close()
	}
}

// authorizeHTTP 按外层 TLS 的客户端证书认节点。
func (s *Server) authorizeHTTP(w http.ResponseWriter, r *http.Request) (context.Context, bool) {
	ctx, aerr := wire.AuthorizeTLS(r.Context(), s.auth, r.TLS)
	if aerr != nil {
		writeStatus(w, httpStatusOf(aerr.Code), aerr)
		return nil, false
	}
	return ctx, true
}

// lookup 取请求头里的会话并核对它属于出示证书的这台机器：server_id 与实例号都要对上
// （同一台服务器下的另一台机器、换机后的旧机器，拿着会话 id 也接不上别人的会话）。
func (s *Server) lookup(ctx context.Context, w http.ResponseWriter, r *http.Request) (*pollSession, bool) {
	p := s.polls.get(r.Header.Get(HeaderSession))
	serverID, _ := wire.ServerIDFrom(ctx)
	instanceID, _ := wire.InstanceIDFrom(ctx)
	if p == nil || p.serverID != serverID || p.instanceID != instanceID {
		writeStatus(w, http.StatusNotFound, wire.Errorf(wire.CodeCanceled, "会话不存在，请重新建流"))
		return nil, false
	}
	p.touch(time.Now())
	return p, true
}

// pollOpen 建会话：请求体是一帧 Hello；回 X-Pandora-Session。驱动在后台 goroutine 里跑，结束原因留给 recv 交付。
func (s *Server) pollOpen(w http.ResponseWriter, r *http.Request) {
	ctx, ok := s.authorizeHTTP(w, r)
	if !ok {
		return
	}
	var hello nodev1.SessionRequest
	if err := framing.Read(io.LimitReader(r.Body, pollBodyLimit), &hello); err != nil || hello.GetHello() == nil {
		writeStatus(w, http.StatusBadRequest, wire.Errorf(wire.CodeInvalidArgument, "建流的第一条消息必须是 Hello"))
		return
	}
	serverID, _ := wire.ServerIDFrom(ctx)
	instanceID, _ := wire.InstanceIDFrom(ctx)
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		writeStatus(w, http.StatusInternalServerError, wire.Errorf(wire.CodeInternal, "internal error"))
		return
	}
	// 驱动的 ctx 不能跟着这个 HTTP 请求结束：用请求 ctx 的值（req_id、鉴权结果）但不继承取消
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &pollSession{
		id: hex.EncodeToString(raw[:]), serverID: serverID, instanceID: instanceID,
		in: make(chan *nodev1.SessionRequest, pollInbound), out: make(chan *nodev1.SessionResponse, pollOutbound),
		done: make(chan struct{}), closed: make(chan struct{}), cancel: cancel, lastSeen: time.Now(),
	}
	p.in <- &hello
	s.polls.add(p)
	go func() {
		err := s.drv.Run(runCtx, p, nodev1.Transport_TRANSPORT_HTTPS)
		e := wire.AsError(err)
		p.mu.Lock()
		if p.result == nil {
			p.result = e
		}
		p.mu.Unlock()
		p.close()
		close(p.done)
	}()
	w.Header().Set(HeaderSession, p.id)
	w.Header().Set("Content-Type", contentFrames)
	w.WriteHeader(http.StatusOK)
}

// pollSend 收节点的一批上行帧。驱动在处理前面的消息时这里会等；上行队列满且超过请求时限就回 503，节点重发。
func (s *Server) pollSend(w http.ResponseWriter, r *http.Request) {
	ctx, ok := s.authorizeHTTP(w, r)
	if !ok {
		return
	}
	p, ok := s.lookup(ctx, w, r)
	if !ok {
		return
	}
	body := io.LimitReader(r.Body, pollBodyLimit)
	for {
		var m nodev1.SessionRequest
		if err := framing.Read(body, &m); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			writeStatus(w, http.StatusBadRequest, wire.Errorf(wire.CodeInvalidArgument, "上行帧不合法"))
			return
		}
		select {
		case p.in <- &m:
		case <-p.closed:
			s.deliverEnd(w, p)
			return
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Content-Type", contentFrames)
	w.WriteHeader(http.StatusOK)
}

// pollRecv 等下行：有消息就把攒着的（最多 pollRecvMax 帧）一次写出；会话结束就写出剩余消息加状态帧。
// 最长挂 pollWait，到时回 200 空体。
func (s *Server) pollRecv(w http.ResponseWriter, r *http.Request) {
	ctx, ok := s.authorizeHTTP(w, r)
	if !ok {
		return
	}
	p, ok := s.lookup(ctx, w, r)
	if !ok {
		return
	}
	timer := time.NewTimer(pollWait)
	defer timer.Stop()
	var first *nodev1.SessionResponse
	select {
	case first = <-p.out:
	case <-p.done:
		s.deliverEnd(w, p)
		return
	case <-timer.C:
		w.Header().Set("Content-Type", contentFrames)
		w.WriteHeader(http.StatusOK)
		return
	case <-r.Context().Done():
		return
	}
	w.Header().Set("Content-Type", contentFrames)
	w.WriteHeader(http.StatusOK)
	if err := framing.WriteMessage(w, first); err != nil {
		return
	}
	for i := 1; i < pollRecvMax; i++ {
		select {
		case m := <-p.out:
			if err := framing.WriteMessage(w, m); err != nil {
				return
			}
		default:
			return
		}
	}
}

// deliverEnd 把会话的结束原因（连同还没取走的下行消息）写给节点，并把会话标成已交付。
func (s *Server) deliverEnd(w http.ResponseWriter, p *pollSession) {
	<-p.done
	p.mu.Lock()
	e := p.result
	p.delivered = true
	p.mu.Unlock()
	if e == nil {
		e = wire.Errorf(wire.CodeCanceled, "会话已结束")
	}
	if e.Code == wire.CodeReenroll {
		w.Header().Set("X-Pandora-Reenroll", "required")
	}
	w.Header().Set("Content-Type", contentFrames)
	w.WriteHeader(http.StatusOK)
	for {
		select {
		case m := <-p.out:
			if err := framing.WriteMessage(w, m); err != nil {
				return
			}
			continue
		default:
		}
		break
	}
	_ = framing.WriteStatus(w, e.Code, e.Msg)
	s.polls.remove(p.id)
}

// pollClose 节点主动结束会话（停机、换通道）。
func (s *Server) pollClose(w http.ResponseWriter, r *http.Request) {
	ctx, ok := s.authorizeHTTP(w, r)
	if !ok {
		return
	}
	p, ok := s.lookup(ctx, w, r)
	if !ok {
		return
	}
	p.mu.Lock()
	if p.result == nil {
		p.result = wire.Errorf(wire.CodeCanceled, "节点关闭会话")
	}
	p.mu.Unlock()
	p.close()
	s.polls.remove(p.id)
	plog.From(ctx).Debug("长轮询会话由节点关闭", zap.String("poll_session", p.id))
	w.WriteHeader(http.StatusOK)
}

var _ wire.Stream = (*pollSession)(nil)

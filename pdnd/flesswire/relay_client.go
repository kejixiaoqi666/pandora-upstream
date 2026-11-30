package flesswire

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/internal/streamframe"
)

// EntryRelay消费已完成REALITY/carrier的连接；内部拨号必须由宿主注入，不自行选owner。
type EntryRelayOptions struct {
	Scope    [16]byte
	Security RelaySecurity
	Dial     func(context.Context) (net.Conn, error)
}

type EntryRelay struct {
	ctx    context.Context
	cancel context.CancelFunc
	opts   EntryRelayOptions
	tls    *tls.Config
	mu     sync.Mutex
	active map[net.Conn]net.Conn
	closed bool
	wg     sync.WaitGroup
	once   sync.Once
}

func NewEntryRelay(parent context.Context, opts EntryRelayOptions) (*EntryRelay, error) {
	if parent == nil || opts.Scope == [16]byte{} || opts.Dial == nil {
		return nil, errRelay
	}
	cfg, err := relayTLSConfig(opts.Security, false)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	r := &EntryRelay{ctx: ctx, cancel: cancel, opts: opts, tls: cfg, active: make(map[net.Conn]net.Conn)}
	go func() { <-ctx.Done(); _ = r.Close() }()
	return r, nil
}

// Forward持续到物理方向连接结束；不理解用户票据，不拨目标，不保存或改变配对状态。
// admitted 可为 nil；owner 对这条方向连接回出准入应答（见 acceptDirection：拒绝时也回 2 字节，
// 状态位为 1）时调用一次，宿主借它归还认证前的名额：入口看不到票据，只认这 2 字节。
func (r *EntryRelay) Forward(request context.Context, source net.Conn, admitted func()) error {
	if source == nil {
		return errRelay
	}
	if request == nil {
		_ = source.Close()
		return errRelay
	}
	r.mu.Lock()
	// 含已准入的会话。要大于宿主的认证前名额（1024）再留出已准入的余量：认证前的空连接占满宿主名额时，
	// 这里也不能满，否则新来的转交（包括正常用户）被拒新挡住。
	if r.closed || len(r.active) >= 4096 {
		r.mu.Unlock()
		_ = source.Close()
		return errRelay
	}
	if _, exists := r.active[source]; exists {
		r.mu.Unlock()
		return errRelay
	}
	r.active[source] = nil
	r.wg.Add(1)
	r.mu.Unlock()
	defer r.wg.Done()
	defer func() { r.mu.Lock(); delete(r.active, source); r.mu.Unlock(); _ = source.Close() }()
	ctx, cancel := context.WithCancel(request)
	stopLife := context.AfterFunc(r.ctx, cancel)
	defer func() { stopLife(); cancel() }()
	handshake, stopHandshake := context.WithTimeout(ctx, 10*time.Second)
	raw, err := r.opts.Dial(handshake)
	if err != nil || raw == nil {
		stopHandshake()
		if raw != nil {
			_ = raw.Close()
		}
		return errRelay
	}
	defer raw.Close()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		stopHandshake()
		return errRelay
	}
	r.active[source] = raw
	r.mu.Unlock()
	stopIO := context.AfterFunc(handshake, func() { _ = raw.Close() })
	conn := tls.Client(raw, r.tls)
	deadline, _ := handshake.Deadline()
	_ = raw.SetDeadline(deadline)
	err = conn.HandshakeContext(handshake)
	if err == nil {
		err = writeRelayHeader(conn, r.opts.Scope, source.RemoteAddr())
	}
	stopped := stopIO()
	stopHandshake()
	if err != nil || !stopped || ctx.Err() != nil {
		return errRelay
	}
	_ = raw.SetDeadline(time.Time{})
	stopTransfer := context.AfterFunc(ctx, func() { _ = raw.Close(); _ = source.Close() })
	defer stopTransfer()
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(conn, source)
		_ = raw.Close()
		_ = source.Close()
		done <- err
	}()
	readErr := forwardAdmission(source, conn, admitted)
	if readErr == nil {
		_, readErr = io.Copy(source, conn)
	}
	_ = raw.Close()
	_ = source.Close()
	writeErr := <-done
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if readErr != nil || writeErr != nil {
		return errRelay
	}
	return nil
}

func (r *EntryRelay) Close() error {
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.cancel()
		active := make([]net.Conn, 0, 2*len(r.active))
		for source, remote := range r.active {
			active = append(active, source)
			if remote != nil {
				active = append(active, remote)
			}
		}
		r.mu.Unlock()
		for _, conn := range active {
			_ = conn.Close()
		}
	})
	r.wg.Wait()
	return nil
}

// forwardAdmission 把 owner 的头 2 字节（方向握手的应答 {1, 状态}）原样转给客户端；状态为 0（准入）时调 admitted。
func forwardAdmission(source net.Conn, owner io.Reader, admitted func()) error {
	var response [2]byte
	if _, err := io.ReadFull(owner, response[:]); err != nil {
		return err
	}
	if err := streamframe.WriteAll(source, response[:]); err != nil {
		return err
	}
	if response == [2]byte{1, 0} && admitted != nil {
		admitted()
	}
	return nil
}

package flesswire

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"
)

// AsymmetricServer 由多个已认证REALITY入口共享同一个owner，不自行监听或拨号。
// Lookup实时读宿主用户表；Handle每条逻辑会话只调用一次，处理完必须关闭流。
type AsymmetricServerOptions struct {
	Scope  [16]byte
	Lookup func(int64) (string, bool)
	Handle func(context.Context, int64, net.Conn)
}

type AsymmetricServer struct {
	ctx     context.Context
	cancel  context.CancelFunc
	owner   *directionOwner
	budget  *directionBudget
	opts    AsymmetricServerOptions
	usersMu sync.Mutex
	mu      sync.Mutex
	closed  bool
	pending map[net.Conn]struct{}
	wg      sync.WaitGroup
	once    sync.Once
}

func NewAsymmetricServer(parent context.Context, opts AsymmetricServerOptions) (*AsymmetricServer, error) {
	if parent == nil || opts.Lookup == nil || opts.Handle == nil {
		return nil, errors.New("fless 非对称服务缺少运行能力")
	}
	owner, err := newDirectionOwner(opts.Scope)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	s := &AsymmetricServer{ctx: ctx, cancel: cancel, owner: owner, budget: newDirectionBudget(), opts: opts, pending: make(map[net.Conn]struct{})}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				owner.sweep(now)
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { <-ctx.Done(); _ = s.Close() }()
	return s, nil
}

// ServePath接收已解密且已完成carrier的连接。成功后路径归owner，不随请求ctx结束。
// 请求ctx只管协商；未确认连接同时受服务取消控制，最多32个并行协商。
func (s *AsymmetricServer) ServePath(request context.Context, conn net.Conn) error {
	if request == nil || conn == nil {
		return errDirectionTicket
	}
	s.mu.Lock()
	if s.closed || len(s.pending) >= 32 {
		s.mu.Unlock()
		_ = conn.Close()
		return errDirectionTicket
	}
	s.pending[conn] = struct{}{}
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()
	defer func() { s.mu.Lock(); delete(s.pending, conn); s.mu.Unlock() }()
	ctx, cancel := context.WithCancel(request)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	var offset uint64
	pair, claims, gate, err := acceptOwnedDirectionLocked(ctx, s.owner, conn, s.opts.Lookup,
		func(p *directionPair, c DirectionClaims, value uint64) error {
			offset = value
			if c.Direction == DirectionUp {
				return nil
			}
			if p.logical == nil {
				if c.Generation != 1 || value != 0 {
					return errDirectionTicket
				}
				return nil
			}
			return p.logical.window.resume(value)
		}, &s.usersMu)
	if err != nil {
		return err
	}
	logical, fresh, err := s.owner.confirm(pair, claims, gate, offset, func(up net.Conn) *directionStream {
		return newDirectionStream(s.ctx, up, true, s.budget)
	})
	if err != nil {
		s.owner.end(pair)
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.owner.end(pair)
		return net.ErrClosed
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		<-gate.done
		s.owner.detach(pair, claims.Direction, gate, time.Now())
	}()
	if fresh {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.owner.end(pair)
			s.opts.Handle(logical.ctx, claims.UserID, logical)
		}()
	}
	s.mu.Unlock()
	return nil
}

// Revoke在宿主完成用户表删除/凭据更新后调用；串行化查凭据与准入，不另存秘密。
func (s *AsymmetricServer) Revoke(user int64) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	s.owner.revoke(user)
}

func (s *AsymmetricServer) Close() error {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.cancel()
		pending := make([]net.Conn, 0, len(s.pending))
		for conn := range s.pending {
			pending = append(pending, conn)
		}
		s.mu.Unlock()
		for _, conn := range pending {
			_ = conn.Close()
		}
		s.owner.close()
	})
	s.wg.Wait()
	return nil
}

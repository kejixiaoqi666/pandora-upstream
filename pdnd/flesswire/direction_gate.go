package flesswire

import (
	"context"
	"net"
	"sync"
	"time"
)

// directionGate 将方向握手提交与实际流量隔离。Close可打断仍未确认的读写。
// 方向票据准入后、确认写成功且握手截止清除之前，不允许逻辑流触碰底层连接。
type directionGate struct {
	net.Conn
	ready        chan struct{}
	done         chan struct{}
	activateOnce sync.Once
	closeOnce    sync.Once
}

func newDirectionGate(conn net.Conn) *directionGate {
	return &directionGate{Conn: conn, ready: make(chan struct{}), done: make(chan struct{})}
}

func (c *directionGate) activate() { c.activateOnce.Do(func() { close(c.ready) }) }

func (c *directionGate) wait() error {
	select {
	case <-c.done:
		return net.ErrClosed
	default:
	}
	select {
	case <-c.ready:
		select {
		case <-c.done:
			return net.ErrClosed
		default:
			return nil
		}
	case <-c.done:
		return net.ErrClosed
	}
}

func (c *directionGate) Read(b []byte) (int, error) {
	if err := c.wait(); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}
func (c *directionGate) Write(b []byte) (int, error) {
	if err := c.wait(); err != nil {
		return 0, err
	}
	return c.Conn.Write(b)
}
func (c *directionGate) Close() error {
	var err error
	c.closeOnce.Do(func() { close(c.done); err = c.Conn.Close() })
	return err
}

// acceptOwnedDirectionLocked只提交一条经过当前用户凭据验证的路径；宿主负责串行用户发布。
// admitChecked内的prepare只预检恢复边界，成功后仍须由宿主启动逻辑会话。
func acceptOwnedDirectionLocked(ctx context.Context, owner *directionOwner, conn net.Conn, lookup func(int64) (string, bool), prepare func(*directionPair, DirectionClaims, uint64) error, users *sync.Mutex) (*directionPair, DirectionClaims, *directionGate, error) {
	var pair *directionPair
	var claims DirectionClaims
	gate := newDirectionGate(conn)
	err := acceptDirection(ctx, conn, func(wire []byte, offset uint64) error {
		if owner == nil || lookup == nil {
			return errDirectionTicket
		}
		parsed, err := decodeDirectionTicket(wire)
		if err != nil || (parsed.Direction == DirectionUp && offset != 0) {
			return errDirectionTicket
		}
		if users != nil {
			users.Lock()
			defer users.Unlock()
		}
		password, ok := lookup(parsed.UserID)
		if !ok || password == "" {
			return errDirectionTicket
		}
		pair, err = owner.admitChecked(wire, password, parsed.Direction, gate, time.Now(), func(p *directionPair) error {
			if prepare != nil {
				return prepare(p, parsed, offset)
			}
			if offset != 0 {
				return errDirectionTicket
			}
			return nil
		})
		if err == nil {
			claims = parsed
		}
		return err
	})
	if err != nil {
		// 已经提交过的方向不能因响应丢失重新使用：仍是当前路径就终止整个会话而非留半配对（见 abandon）。
		// 已被新代次替换是正常结局，返回 net.ErrClosed：宿主上报连接失败时跳过，不记到正常用户的来源上。
		if pair != nil && !owner.abandon(pair, gate) {
			err = net.ErrClosed
		}
		_ = gate.Close()
		return nil, DirectionClaims{}, nil, err
	}
	gate.activate()
	return pair, claims, gate, nil
}

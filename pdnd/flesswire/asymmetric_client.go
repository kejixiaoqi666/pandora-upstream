package flesswire

import (
	"context"
	"net"
	"time"
)

// AsymmetricClientOptions的Dial须先完成所选端点的REALITY与carrier，不自动直连或降级。
// 每条新逻辑会话使用新的随机ID；上行失败不可重建原请求。
type AsymmetricClientOptions struct {
	Scope    [16]byte
	UserID   int64
	Password string
	Dial     func(context.Context, byte) (net.Conn, error)
}

// AsymmetricConn是一条逻辑会话；迁移只更换下行，保留内层会话和目标连接。
type AsymmetricConn struct {
	*directionStream
	opts        AsymmetricClientOptions
	session     [16]byte
	migrateGate chan struct{}
}

func DialAsymmetric(request, lifetime context.Context, opts AsymmetricClientOptions) (*AsymmetricConn, error) {
	if request == nil || lifetime == nil || opts.Scope == [16]byte{} || opts.UserID <= 0 || opts.Password == "" || opts.Dial == nil {
		return nil, errDirectionTicket
	}
	id, err := newDirectionID()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(request, 15*time.Second)
	stop := context.AfterFunc(lifetime, cancel)
	defer func() { stop(); cancel() }()
	c := &AsymmetricConn{opts: opts, session: id, migrateGate: make(chan struct{}, 1)}
	up, err := c.dialPath(ctx, DirectionUp, 1, 0)
	if err != nil {
		return nil, err
	}
	c.directionStream = newDirectionStream(lifetime, up, false, nil)
	down, err := c.dialPath(ctx, DirectionDown, 1, 0)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	if err := c.attachDownlink(down, 1, 0); err != nil {
		_ = down.Close()
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func (c *AsymmetricConn) dialPath(ctx context.Context, direction byte, generation, offset uint64) (net.Conn, error) {
	now := time.Now()
	nonce, err := newDirectionID()
	if err != nil {
		return nil, err
	}
	claims := DirectionClaims{Direction: direction, Scope: c.opts.Scope, UserID: c.opts.UserID,
		SessionID: c.session, Generation: generation, IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 30, Nonce: nonce}
	ticket, err := encodeDirectionTicket(c.opts.Password, claims, now)
	if err != nil {
		return nil, err
	}
	conn, err := c.opts.Dial(ctx, direction)
	if err != nil {
		return nil, errDirectionTicket
	}
	if conn == nil {
		return nil, errDirectionTicket
	}
	if err := connectDirection(ctx, conn, ticket, offset); err != nil {
		return nil, err
	}
	return conn, nil
}

// MigrateDownlink仅在旧路径读取任务结束后续接；不与仍在消费的旧路径争抢offset。
// 协商可能已提交代次时发生错误，直接结束逻辑会话，不用下一代重试掩盖不确定状态。
func (c *AsymmetricConn) MigrateDownlink(request context.Context) error {
	if request == nil || c.ctx.Err() != nil {
		return net.ErrClosed
	}
	if err := request.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(request, 15*time.Second)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	select {
	case c.migrateGate <- struct{}{}:
		defer func() { <-c.migrateGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	generation := c.generation
	old, oldCancel := c.down, c.downCancel
	c.mu.Unlock()
	if generation == ^uint64(0) {
		c.abort()
		return errDirectionTicket
	}
	if oldCancel != nil {
		oldCancel()
	}
	if old != nil {
		_ = old.Close()
	}
	// 等旧接收任务完成，防止部分帧正在交给逻辑读者时读取了过时offset。
	if err := c.waitDownlink(ctx); err != nil {
		c.abort()
		return err
	}
	offset := c.receiver.position()
	conn, err := c.dialPath(ctx, DirectionDown, generation+1, offset)
	if err != nil {
		c.abort()
		return err
	}
	if err := c.attachDownlink(conn, generation+1, offset); err != nil {
		_ = conn.Close()
		c.abort()
		return err
	}
	return nil
}

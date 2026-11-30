package flesswire

import (
	"context"
	"net"
)

func (c *Client) dialAsymmetric(ctx context.Context, opts AsymmetricClientOptions) (net.Conn, error) {
	conn, err := DialAsymmetric(ctx, c.ctx, opts)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	c.paths[conn] = struct{}{}
	c.mu.Unlock()
	return &clientAsymmetricConn{AsymmetricConn: conn, owner: c}, nil
}

type clientAsymmetricConn struct {
	*AsymmetricConn
	owner *Client
}

func (c *clientAsymmetricConn) Close() error {
	err := c.AsymmetricConn.Close()
	c.owner.mu.Lock()
	delete(c.owner.paths, c.AsymmetricConn)
	c.owner.mu.Unlock()
	return err
}

// MigrateDownlink迁移当前池内非对称会话，不重拨逻辑目标；standard没有路径时拒绝。
// 宿主决定何时迁移，不启动自动节点切换。
func (c *Client) MigrateDownlink(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return net.ErrClosed
	}
	paths := make([]*AsymmetricConn, 0, len(c.paths))
	for path := range c.paths {
		paths = append(paths, path)
	}
	c.mu.Unlock()
	if len(paths) == 0 {
		return errDirectionTicket
	}
	for _, path := range paths {
		if err := path.MigrateDownlink(ctx); err != nil {
			return err
		}
	}
	return nil
}

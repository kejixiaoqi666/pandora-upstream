package flesswire

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	anytls "github.com/aegispanel/nodeagent/internal/nativewire/anytls"
	"github.com/aegispanel/nodeagent/internal/streamframe"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
)

// ClientOptions 的 Dial 必须返回已经认证的 REALITY 连接，且遵守取消和平台网络保护。
type ClientOptions struct {
	Password string
	Carrier  string
	Dial     func(context.Context) (net.Conn, error)
	// Asymmetric提供已完成各路径REALITY/carrier的拨号；设置时不再重复包carrier。
	Asymmetric *AsymmetricClientOptions
}

// Client 持有一个节点的 AnyTLS 会话池，协议层不自行创建上游 socket。
type Client struct {
	mu        sync.Mutex
	closed    bool
	closeDone chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	pool      *anytls.Client
	pending   sync.WaitGroup
	paths     map[*AsymmetricConn]struct{}
}

func NewClient(parent context.Context, opts ClientOptions) (*Client, error) {
	if parent == nil || opts.Password == "" || (opts.Asymmetric == nil && (opts.Dial == nil || !validCarrier(opts.Carrier))) {
		return nil, errors.New("fless 客户端配置不完整")
	}
	if opts.Asymmetric != nil {
		asymmetric := *opts.Asymmetric
		if asymmetric.Scope == [16]byte{} || asymmetric.UserID <= 0 || asymmetric.Dial == nil || asymmetric.Password != opts.Password || opts.Dial != nil {
			return nil, errors.New("fless 非对称客户端配置不一致")
		}
		opts.Asymmetric = &asymmetric
	}
	ctx, cancel := context.WithCancel(parent)
	c := &Client{ctx: ctx, cancel: cancel, closeDone: make(chan struct{}), paths: make(map[*AsymmetricConn]struct{})}
	pool, err := anytls.NewClient(ctx, anytls.ClientConfig{
		Password: opts.Password, Logger: logger.NOP(),
		IdleSessionCheckInterval: 30 * time.Second, IdleSessionTimeout: 30 * time.Second,
		DialOut: func(request context.Context) (net.Conn, error) {
			combined, stop := context.WithCancel(request)
			stopLife := context.AfterFunc(ctx, stop)
			defer func() { stopLife(); stop() }()
			if opts.Asymmetric != nil {
				return c.dialAsymmetric(combined, *opts.Asymmetric)
			}
			raw, err := opts.Dial(combined)
			if err != nil {
				return nil, err
			}
			owned := &lifecycleConn{Conn: raw}
			owned.stop = context.AfterFunc(ctx, func() { _ = raw.Close() })
			conn, err := ClientCarrier(combined, owned, opts.Carrier)
			if err != nil {
				_ = owned.Close()
			}
			return conn, err
		},
	})
	if err != nil {
		cancel()
		return nil, err
	}
	c.pool = pool
	return c, nil
}

// 生命周期属于整个节点，而不是创建该连接的首个请求；连接入池前也可被关闭打断。
type lifecycleConn struct {
	net.Conn
	stop func() bool
}

func (c *lifecycleConn) Close() error {
	c.stop()
	return c.Conn.Close()
}

func validCarrier(carrier string) bool {
	return carrier == "direct" || carrier == "ftps" || carrier == "webdav"
}

func (c *Client) DialTCP(ctx context.Context, dest M.Socksaddr) (*Stream, error) {
	if !dest.IsValid() || dest.Port == 0 {
		return nil, ErrTargetRefused
	}
	return c.openStream(ctx, dest)
}

func (c *Client) openStream(ctx context.Context, dest M.Socksaddr) (*Stream, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, net.ErrClosed
	}
	c.pending.Add(1)
	c.mu.Unlock()
	defer c.pending.Done()
	combined, cancel := context.WithTimeout(ctx, 15*time.Second)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	raw, err := c.pool.CreateProxy(combined, dest)
	if err != nil {
		return nil, err
	}
	return ConfirmStream(combined, raw)
}

func (c *Client) ListenUDP(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	dest, err := streamframe.UDPAssociationDestination(dest)
	if err != nil {
		return nil, ErrTargetRefused
	}
	stream, err := c.openStream(ctx, uot.RequestDestination(uot.Version))
	if err != nil {
		return nil, err
	}
	conn, err := (&uot.Client{Version: uot.Version}).DialConn(stream, false, dest)
	if err != nil {
		_ = stream.Close()
		return nil, err
	}
	return streamframe.BoundedPacket(conn), nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		<-c.closeDone
		return nil
	}
	c.closed = true
	c.cancel()
	c.mu.Unlock()
	defer close(c.closeDone)
	// 先结束已经建立的池，打断等待目标确认的请求，再等建连结束，最后清理竞态加入的会话。
	_ = c.pool.Close()
	c.pending.Wait()
	return c.pool.Close()
}

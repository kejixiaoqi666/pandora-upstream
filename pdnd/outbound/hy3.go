package outbound

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
	M "github.com/sagernet/sing/common/metadata"
)

func init() { Register("hy3", newHY3) }

// HY3Config 是中立出站配置，不把第三方格式别名混入协议实现。
type HY3Config struct {
	Server            string `json:"server"`
	ServerPort        uint16 `json:"server_port"`
	Password          string `json:"password"`
	ServerName        string `json:"server_name,omitempty"`
	Insecure          bool   `json:"insecure,omitempty"`
	CertificateSHA256 string `json:"certificate_sha256,omitempty"`
	Mode              string `json:"mode,omitempty"`
	Obfs              string `json:"obfs,omitempty"`
	ObfsPassword      string `json:"obfs_password,omitempty"`
	Caps              string `json:"caps,omitempty"`
	FECGroup          int    `json:"fec_group,omitempty"`
	TCPFallback       bool   `json:"tcp_fallback,omitempty"`
}

type hy3Out struct {
	instanceIdentity
	tag        string
	opts       hy3client.Options
	dialer     Dialer
	server     M.Socksaddr
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	client     *hy3client.Client
	connecting chan struct{}
	retryAt    time.Time
	lastErr    error
	closed     bool
}

func newHY3(o Options) (Outbound, error) {
	if o.Dialer == nil {
		return nil, errors.New("hy3 缺少上游拨号器")
	}
	cfg, opts, err := hy3Settings(o.Settings)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &hy3Out{tag: o.Tag, opts: opts, dialer: o.Dialer,
		server: M.ParseSocksaddrHostPort(cfg.Server, cfg.ServerPort), ctx: ctx, cancel: cancel}
	h.opts.OpenPacket = h.openPacket
	h.opts.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return h.dialer.DialContext(ctx, network, h.server)
	}
	return h, nil
}

func (h *hy3Out) Tag() string  { return h.tag }
func (h *hy3Out) Type() string { return "hy3" }

// 等待者可以独立取消；共享握手由出站生命周期持有，不被第一个请求提前取消。
func (h *hy3Out) session(ctx context.Context) (*hy3client.Client, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			return nil, net.ErrClosed
		}
		if h.client != nil {
			select {
			case <-h.client.Closed():
				_ = h.client.Close()
				h.client = nil
			default:
				c := h.client
				h.mu.Unlock()
				return c, nil
			}
		}
		if wait := h.connecting; wait != nil {
			h.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if time.Now().Before(h.retryAt) {
			err := h.lastErr
			h.mu.Unlock()
			return nil, err
		}
		wait := make(chan struct{})
		h.connecting = wait
		h.mu.Unlock()
		go h.connect(wait)
	}
}

// hy3UDPAttempt 是自动回落时先试 UDP 的时限：运营商封 UDP 时 QUIC 收不到任何回包，只能等超时。
// 正常线路的 QUIC 握手加认证在 1 秒内，留足余量又不让首连在封 UDP 的网络里等太久。
var hy3UDPAttempt = 4 * time.Second

func (h *hy3Out) connect(wait chan struct{}) {
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	c, err := h.dial(ctx)
	cancel()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		if c != nil {
			_ = c.Close()
		}
	} else if err != nil {
		// 不暴露节点地址、凭据或 TLS 错误中的现场值。
		h.lastErr = safeHY3Error(err)
		h.retryAt = time.Now().Add(time.Second)
	} else {
		h.client = c
		h.lastErr = nil
		h.retryAt = time.Time{}
	}
	h.connecting = nil
	close(wait)
}

// dial 选承载：显式 tcp_fallback 只走 TCP；节点声明了 tcp-fallback 能力（caps）而没有显式要求时先试 UDP，
// hy3UDPAttempt 内建不成再改走 TCP（回落承载不叠 UDP 混淆）；都没有就只走 UDP。
// TCP 承载是逐包套 TLS 记录、逐包一次系统调用，吞吐与 CPU 都明显不如 UDP，只在 UDP 不通时用。
// 口令错（服务端按伪装站点回 404）换承载也不会对，直接报错。
func (h *hy3Out) dial(ctx context.Context) (*hy3client.Client, error) {
	if h.opts.TCPFallback || !h.opts.Caps.Has(hy3wire.CapTCPFallback) {
		return hy3client.Dial(ctx, h.opts)
	}
	udpCtx, cancel := context.WithTimeout(ctx, hy3UDPAttempt)
	c, err := hy3client.Dial(udpCtx, h.opts)
	cancel()
	if err == nil || ctx.Err() != nil || errors.Is(err, hy3client.ErrAuthFailed) {
		return c, err
	}
	tcp := h.opts
	tcp.TCPFallback, tcp.Obfs2Password = true, ""
	return hy3client.Dial(ctx, tcp)
}

func (h *hy3Out) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	c, err := h.session(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := c.DialTCPConfirmed(ctx, dest.String())
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrHY3Target
	}
	return conn, nil
}

func (h *hy3Out) ListenUDP(ctx context.Context, _ M.Socksaddr) (net.PacketConn, error) {
	c, err := h.session(ctx)
	if err != nil {
		return nil, err
	}
	s, err := c.ListenUDP()
	if err != nil {
		return nil, err
	}
	// ctx 只管建立（同 net.ListenConfig）：宿主常拿拨号超时的 ctx 来建、建好即取消，通道活到 Close。
	return newHY3Packet(context.WithoutCancel(ctx), s), nil
}

func (h *hy3Out) Close() error {
	h.mu.Lock()
	h.closed = true
	h.cancel()
	c, wait := h.client, h.connecting
	h.client = nil
	h.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	if wait != nil {
		<-wait
	}
	return nil
}

func (h *hy3Out) openPacket(ctx context.Context, _ string) (net.PacketConn, net.Addr, error) {
	c, err := h.dialer.DialContext(ctx, "udp", h.server)
	if err != nil {
		return nil, nil, err
	}
	return &connectedPacket{Conn: c}, c.RemoteAddr(), nil
}

// connectedPacket 只允许向已由拨号器选择的上游发包，不允许调用方另换目标。
type connectedPacket struct{ net.Conn }

func (p *connectedPacket) ReadFrom(b []byte) (int, net.Addr, error) {
	n, err := p.Read(b)
	return n, p.RemoteAddr(), err
}
func (p *connectedPacket) WriteTo(b []byte, a net.Addr) (int, error) {
	if a == nil || a.String() != p.RemoteAddr().String() {
		return 0, fmt.Errorf("hy3 包目标与连接不一致")
	}
	return p.Write(b)
}

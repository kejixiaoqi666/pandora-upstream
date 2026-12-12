package outbound

import (
	"context"
	"fmt"
	"net"
	"time"

	anytls "github.com/anytls/sing-anytls"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
)

func init() { Register("anytls", newAnyTLS) }

// anytlsOut 拨第三方 AnyTLS 节点：TLS 上的多路会话，空闲会话复用。只做 TCP。
type anytlsOut struct {
	instanceIdentity
	tag    string
	client *anytls.Client
}

func newAnyTLS(o Options) (Outbound, error) {
	server, err := Server(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if o.Dialer == nil {
		return nil, fmt.Errorf("出站 %s 没有拨号器", o.Tag)
	}
	password := Str(o.Settings, "password")
	if password == "" {
		return nil, fmt.Errorf("出站 %s: 缺少 password", o.Tag)
	}
	sec, err := parseStreamSecurity(o.Settings, true)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if sec.reality != nil {
		return nil, fmt.Errorf("出站 %s: AnyTLS 出站暂不支持 REALITY", o.Tag)
	}
	dialer := o.Dialer
	client, err := anytls.NewClient(context.Background(), anytls.ClientConfig{
		Password:                 password,
		IdleSessionCheckInterval: 30 * time.Second,
		IdleSessionTimeout:       30 * time.Second,
		Logger:                   logger.NOP(), // 会话收到服务端告警或填充更新时会调 logger，不能是 nil
		DialOut: func(ctx context.Context) (net.Conn, error) {
			return dialSecured(ctx, dialer, server, sec, "AnyTLS")
		},
	})
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	return &anytlsOut{tag: o.Tag, client: client}, nil
}

func (a *anytlsOut) Tag() string  { return a.tag }
func (a *anytlsOut) Type() string { return "anytls" }
func (a *anytlsOut) Close() error { return a.client.Close() }

func (a *anytlsOut) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	conn, err := a.client.CreateProxy(ctx, dest)
	if err != nil {
		return nil, fmt.Errorf("AnyTLS 建流: %w", err)
	}
	return conn, nil
}

func (a *anytlsOut) ListenUDP(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, ErrUDPNotSupported
}

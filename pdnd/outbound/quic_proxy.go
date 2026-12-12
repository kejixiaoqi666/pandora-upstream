package outbound

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	hy2 "github.com/sagernet/sing-quic/hysteria2"
	"github.com/sagernet/sing-quic/tuic"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
)

func init() {
	Register("hysteria2", newHysteria2)
	Register("tuic", newTUIC)
}

// quicClient 是 hysteria2 / tuic 客户端共有的方法。
type quicClient interface {
	DialConn(ctx context.Context, destination M.Socksaddr) (net.Conn, error)
	ListenPacket(ctx context.Context) (net.PacketConn, error)
	CloseWithError(err error) error
}

// quicOut 拨第三方 Hysteria2 / TUIC 节点：一条 QUIC 连接上开流，UDP 走数据报。
type quicOut struct {
	instanceIdentity
	tag    string
	typ    string
	client quicClient
}

func (q *quicOut) Tag() string  { return q.tag }
func (q *quicOut) Type() string { return q.typ }
func (q *quicOut) Close() error { return q.client.CloseWithError(nil) }

func (q *quicOut) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	conn, err := q.client.DialConn(ctx, dest)
	if err != nil {
		return nil, fmt.Errorf("%s 建流: %w", q.typ, err)
	}
	return conn, nil
}

func (q *quicOut) ListenUDP(ctx context.Context, _ M.Socksaddr) (net.PacketConn, error) {
	pc, err := q.client.ListenPacket(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s UDP: %w", q.typ, err)
	}
	return pc, nil
}

func quicCommon(o Options) (M.Socksaddr, *quicTLS, error) {
	server, err := Server(o.Settings)
	if err != nil {
		return server, nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if o.Dialer == nil {
		return server, nil, fmt.Errorf("出站 %s 没有拨号器", o.Tag)
	}
	if Str(o.Settings, "reality_public_key") != "" {
		return server, nil, fmt.Errorf("出站 %s: QUIC 协议不支持 REALITY", o.Tag)
	}
	tlsCfg, err := newQUICTLS(o.Settings, server)
	if err != nil {
		return server, nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	return server, tlsCfg, nil
}

func newHysteria2(o Options) (Outbound, error) {
	server, tlsCfg, err := quicCommon(o)
	if err != nil {
		return nil, err
	}
	password := Str(o.Settings, "password")
	if password == "" {
		return nil, fmt.Errorf("出站 %s: 缺少 password", o.Tag)
	}
	up, down := Int(o.Settings, "up_mbps"), Int(o.Settings, "down_mbps")
	if up < 0 || down < 0 {
		return nil, fmt.Errorf("出站 %s: 带宽不能为负", o.Tag)
	}
	client, err := hy2.NewClient(hy2.ClientOptions{
		Context:            context.Background(),
		Dialer:             o.Dialer,
		Logger:             logger.NOP(),
		ServerAddress:      server,
		Password:           password,
		SalamanderPassword: Str(o.Settings, "obfs_password"),
		SendBPS:            uint64(up) * 125000,
		ReceiveBPS:         uint64(down) * 125000,
		TLSConfig:          tlsCfg,
	})
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	return &quicOut{tag: o.Tag, typ: "hysteria2", client: client}, nil
}

func newTUIC(o Options) (Outbound, error) {
	server, tlsCfg, err := quicCommon(o)
	if err != nil {
		return nil, err
	}
	id, _, err := parseUUID(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	var udpStream bool
	switch mode := strings.ToLower(Str(o.Settings, "udp_relay_mode")); mode {
	case "", "native":
	case "quic":
		udpStream = true
	default:
		return nil, fmt.Errorf("出站 %s: udp_relay_mode %q 不支持", o.Tag, mode)
	}
	client, err := tuic.NewClient(tuic.ClientOptions{
		Context:           context.Background(),
		Dialer:            o.Dialer,
		ServerAddress:     server,
		TLSConfig:         tlsCfg,
		UUID:              id,
		Password:          Str(o.Settings, "password"),
		CongestionControl: strings.ToLower(Str(o.Settings, "congestion_control")),
		UDPStream:         udpStream,
		Heartbeat:         10 * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	return &quicOut{tag: o.Tag, typ: "tuic", client: client}, nil
}

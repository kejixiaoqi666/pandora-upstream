package outbound

import (
	"context"
	"fmt"
	"net"

	vmess "github.com/sagernet/sing-vmess"
	"github.com/sagernet/sing-vmess/vless"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/internal/nativewire/vlessvision"
)

func init() { Register("vless", newVLESS) }

const flowVision = "xtls-rprx-vision"

// vlessOut 拨第三方 VLESS 节点：裸 TCP + TLS / REALITY，可选 xtls-rprx-vision；UDP 走 XUDP。
type vlessOut struct {
	instanceIdentity
	tag    string
	server M.Socksaddr
	dialer Dialer
	sec    streamSecurity
	key    [16]byte
	flow   string
	client *vless.Client
}

func newVLESS(o Options) (Outbound, error) {
	server, err := Server(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if o.Dialer == nil {
		return nil, fmt.Errorf("出站 %s 没有拨号器", o.Tag)
	}
	key, id, err := parseUUID(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	sec, err := parseStreamSecurity(o.Settings, false)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	flow := Str(o.Settings, "flow")
	switch flow {
	case "":
	case flowVision:
		if !sec.secured() {
			return nil, fmt.Errorf("出站 %s: xtls-rprx-vision 需要 TLS 或 REALITY", o.Tag)
		}
	default:
		return nil, fmt.Errorf("出站 %s: 不支持的 flow %q", o.Tag, flow)
	}
	client, err := vless.NewClient(id, "", logger.NOP())
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	return &vlessOut{tag: o.Tag, server: server, dialer: o.Dialer, sec: sec, key: key, flow: flow, client: client}, nil
}

func (v *vlessOut) Tag() string  { return v.tag }
func (v *vlessOut) Type() string { return "vless" }
func (v *vlessOut) Close() error { return nil }

// open 建好 TLS 后套 VLESS 请求头（command 决定 TCP 还是 XUDP），有 vision 时再套 vision；请求头立即发出，
// 目标先说话的协议（SMTP 之类）也能拿到回应。
func (v *vlessOut) open(ctx context.Context, command byte, dest M.Socksaddr) (net.Conn, error) {
	tlsConn, err := dialSecured(ctx, v.dialer, v.server, v.sec, "VLESS")
	if err != nil {
		return nil, err
	}
	remote := vless.NewConn(tlsConn, v.key, command, dest, v.flow)
	var conn net.Conn = remote
	if v.flow == flowVision {
		vc, err := vlessvision.NewVisionConn(remote, tlsConn, v.key, logger.NOP())
		if err != nil {
			_ = tlsConn.Close()
			return nil, fmt.Errorf("初始化 vision: %w", err)
		}
		conn = vc
	}
	if _, err := remote.Write(nil); err != nil {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("发送 VLESS 请求: %w", err)
	}
	return conn, nil
}

func (v *vlessOut) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	return v.open(ctx, vmess.CommandTCP, dest)
}

func (v *vlessOut) ListenUDP(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	conn, err := v.open(ctx, vmess.CommandMux, dest)
	if err != nil {
		return nil, err
	}
	return vmess.NewXUDPConn(conn, dest), nil
}

package outbound

import (
	"context"
	"fmt"
	"net"
	"strings"

	vmess "github.com/sagernet/sing-vmess"
	M "github.com/sagernet/sing/common/metadata"
)

func init() { Register("vmess", newVMess) }

// vmessOut 拨第三方 VMess 节点：裸 TCP，可选 TLS；UDP 走 XUDP。
type vmessOut struct {
	instanceIdentity
	tag    string
	server M.Socksaddr
	dialer Dialer
	sec    streamSecurity
	client *vmess.Client
}

var vmessSecurities = map[string]bool{"auto": true, "none": true, "zero": true, "aes-128-gcm": true, "chacha20-poly1305": true}

func newVMess(o Options) (Outbound, error) {
	server, err := Server(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if o.Dialer == nil {
		return nil, fmt.Errorf("出站 %s 没有拨号器", o.Tag)
	}
	_, id, err := parseUUID(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	sec, err := parseStreamSecurity(o.Settings, false)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if sec.reality != nil {
		return nil, fmt.Errorf("出站 %s: VMess 不支持 REALITY", o.Tag)
	}
	security := strings.ToLower(Str(o.Settings, "security"))
	if security == "" {
		security = "auto"
	}
	// aes-128-cfb 是 alterId>0 时代的旧加密，不收。
	if !vmessSecurities[security] {
		return nil, fmt.Errorf("出站 %s: VMess 加密 %q 不支持", o.Tag, security)
	}
	if alter := Int(o.Settings, "alter_id"); alter != 0 {
		return nil, fmt.Errorf("出站 %s: 只支持 alter_id=0（AEAD）", o.Tag)
	}
	client, err := vmess.NewClient(id, security, 0)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	return &vmessOut{tag: o.Tag, server: server, dialer: o.Dialer, sec: sec, client: client}, nil
}

func (v *vmessOut) Tag() string  { return v.tag }
func (v *vmessOut) Type() string { return "vmess" }
func (v *vmessOut) Close() error { return nil }

func (v *vmessOut) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	conn, err := dialSecured(ctx, v.dialer, v.server, v.sec, "VMess")
	if err != nil {
		return nil, err
	}
	out, err := v.client.DialConn(conn, dest)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("VMess 握手: %w", err)
	}
	return out, nil
}

func (v *vmessOut) ListenUDP(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	conn, err := dialSecured(ctx, v.dialer, v.server, v.sec, "VMess")
	if err != nil {
		return nil, err
	}
	out, err := v.client.DialXUDPPacketConn(conn, dest)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("VMess UDP 握手: %w", err)
	}
	return out, nil
}

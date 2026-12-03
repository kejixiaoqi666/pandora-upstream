// Package hostnet 把宿主的 socket 控制套到客户端协议出站（Pandora 内核即 mihomo 分支引用）的全部 socket 上：
// 到节点的 TCP、UDP，以及 Fraw 的 ICE（候选 socket、STUN 与连通性检查）。
// 桌面 TUN 模式下的控制是绑物理网卡，Android 是 VpnService.protect；协议层不另建裸 socket。
package hostnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/aegispanel/nodeagent/internal/udpbatch"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	M "github.com/sagernet/sing/common/metadata"
)

// Network 实现 outbound.Dialer 与 outbound.FrawNetworkProvider。零值不可用：Control 必填。
type Network struct {
	// Control 在每个 socket 建好之后、连接或绑定之前调用；返回错误则放弃这个 socket。
	Control func(network, address string, conn syscall.RawConn) error
	// Interface 决定 ICE 能用哪些网卡；nil 表示都能用。
	Interface func(name string) bool
	// Resolve 解析节点域名；nil 用 outbound.SystemResolver()。宿主 TUN 若用 fake-ip，
	// 系统解析会拿到假地址，宿主应注入不经 TUN 的解析器（节点地址是 IP 时用不到）。
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
}

func (n *Network) dialer() *net.Dialer {
	return &net.Dialer{Timeout: 10 * time.Second, Control: n.Control}
}

func (n *Network) listenConfig() *net.ListenConfig {
	return &net.ListenConfig{Control: n.Control}
}

func (n *Network) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if n.Resolve != nil {
		return n.Resolve(ctx, host)
	}
	return outbound.SystemResolver().LookupNetIP(ctx, "ip", host)
}

// DialContext 连节点服务器（不做私网拦截：节点地址是订阅给的）。域名按 IPv4 优先逐个试。
func (n *Network) DialContext(ctx context.Context, network string, dest M.Socksaddr) (net.Conn, error) {
	if dest.IsIP() {
		return n.dialer().DialContext(ctx, network, dest.String())
	}
	addrs, err := n.resolve(ctx, dest.Fqdn)
	if err != nil {
		return nil, err
	}
	lastErr := errors.New("没有可用地址")
	for _, addr := range preferIPv4(addrs) {
		conn, err := n.dialer().DialContext(ctx, network, netip.AddrPortFrom(addr, dest.Port).String())
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, fmt.Errorf("连接节点: %w", lastErr)
}

// ListenPacket 给 HY3 这类 UDP 出站：协议族跟目标走。
func (n *Network) ListenPacket(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	network := "udp4"
	if dest.IsIP() && dest.Addr.Is6() && !dest.Addr.Is4In6() {
		network = "udp6"
	}
	pc, err := n.listenConfig().ListenPacket(ctx, network, ":0")
	if err != nil {
		return nil, err
	}
	udpbatch.EnlargeBuffers(pc)
	return pc, nil
}

// FrawNetwork 给 ICE：只暴露 Interface 放行的网卡，建 socket 的方法都经 Control。
func (n *Network) FrawNetwork() (transport.Net, error) {
	if n.Control == nil {
		return nil, errors.New("宿主没有提供 socket 控制")
	}
	inner, err := stdnet.NewNet()
	if err != nil {
		return nil, err
	}
	return &pionNet{Net: inner, host: n}, nil
}

func preferIPv4(addrs []netip.Addr) []netip.Addr {
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if a.Is4() || a.Is4In6() {
			out = append(out, a)
		}
	}
	for _, a := range addrs {
		if !a.Is4() && !a.Is4In6() {
			out = append(out, a)
		}
	}
	return out
}

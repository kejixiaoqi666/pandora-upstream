package hostnet

import (
	"context"
	"errors"
	"net"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
)

// pionNet 是 pion 的网络抽象：网卡列表只剩宿主放行的，建 socket 的方法都经宿主控制。
type pionNet struct {
	*stdnet.Net
	host *Network
}

var errOtherInterface = errors.New("宿主不允许使用这块网卡")

func (n *pionNet) allowed(name string) bool {
	return n.host.Interface == nil || n.host.Interface(name)
}

func (n *pionNet) Interfaces() ([]*transport.Interface, error) {
	all, err := n.Net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []*transport.Interface
	for _, iface := range all {
		if n.allowed(iface.Name) {
			out = append(out, iface)
		}
	}
	if len(out) == 0 {
		return nil, errOtherInterface
	}
	return out, nil
}

func (n *pionNet) InterfaceByIndex(index int) (*transport.Interface, error) {
	iface, err := n.Net.InterfaceByIndex(index)
	if err != nil || !n.allowed(iface.Name) {
		return nil, errOtherInterface
	}
	return iface, nil
}

func (n *pionNet) InterfaceByName(name string) (*transport.Interface, error) {
	if !n.allowed(name) {
		return nil, errOtherInterface
	}
	return n.Net.InterfaceByName(name)
}

func (n *pionNet) ListenPacket(network, address string) (net.PacketConn, error) {
	return n.host.listenConfig().ListenPacket(context.Background(), network, address)
}

func (n *pionNet) ListenUDP(network string, locAddr *net.UDPAddr) (transport.UDPConn, error) {
	address := ""
	if locAddr != nil {
		address = locAddr.String()
	}
	pc, err := n.host.listenConfig().ListenPacket(context.Background(), network, address)
	if err != nil {
		return nil, err
	}
	udp, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		return nil, errors.New("不是 UDP socket")
	}
	return udp, nil
}

func (n *pionNet) Dial(network, address string) (net.Conn, error) {
	return n.host.dialer().Dial(network, address)
}

func (n *pionNet) DialUDP(network string, laddr, raddr *net.UDPAddr) (transport.UDPConn, error) {
	d := n.host.dialer()
	if laddr != nil {
		d.LocalAddr = laddr
	}
	conn, err := d.Dial(network, raddr.String())
	if err != nil {
		return nil, err
	}
	udp, ok := conn.(*net.UDPConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("不是 UDP socket")
	}
	return udp, nil
}

func (n *pionNet) DialTCP(network string, laddr, raddr *net.TCPAddr) (transport.TCPConn, error) {
	d := n.host.dialer()
	if laddr != nil {
		d.LocalAddr = laddr
	}
	conn, err := d.Dial(network, raddr.String())
	if err != nil {
		return nil, err
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("不是 TCP socket")
	}
	return tcp, nil
}

func (n *pionNet) ListenTCP(network string, laddr *net.TCPAddr) (transport.TCPListener, error) {
	address := ""
	if laddr != nil {
		address = laddr.String()
	}
	l, err := n.host.listenConfig().Listen(context.Background(), network, address)
	if err != nil {
		return nil, err
	}
	tl, ok := l.(*net.TCPListener)
	if !ok {
		_ = l.Close()
		return nil, errors.New("不是 TCP 监听")
	}
	return tcpListener{tl}, nil
}

type tcpListener struct{ *net.TCPListener }

func (l tcpListener) AcceptTCP() (transport.TCPConn, error) { return l.TCPListener.AcceptTCP() }

func (n *pionNet) CreateDialer(d *net.Dialer) transport.Dialer {
	copied := *d
	copied.Control = n.host.Control
	return n.Net.CreateDialer(&copied)
}

func (n *pionNet) CreateListenConfig(lc *net.ListenConfig) transport.ListenConfig {
	copied := *lc
	copied.Control = n.host.Control
	return n.Net.CreateListenConfig(&copied)
}

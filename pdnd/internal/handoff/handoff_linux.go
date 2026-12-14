// Package handoff 在启动缓存入站时按原始监听参数认领父进程的 socket。
package handoff

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

type key struct{ Network, Address string }
type entry struct {
	Key   key
	Local string
}
type socket struct {
	key
	tcp     net.Listener
	udp     *packet
	gate    chan struct{}
	done    chan struct{}
	claimed bool
}

var registry = struct {
	sync.Mutex
	live    map[*socket]bool
	gate    chan struct{}
	pending *Transfer
	invalid bool
}{live: make(map[*socket]bool)}

func open(k key, datagram bool) (*socket, error) {
	registry.Lock()
	defer registry.Unlock()
	if registry.gate != nil {
		for s := range registry.live {
			if !s.claimed && s.key == k && (s.udp != nil) == datagram {
				s.claimed = true
				return s, nil
			}
		}
		return nil, fmt.Errorf("handoff: 未继承 %v", k)
	}
	s := &socket{key: k, done: make(chan struct{})}
	if datagram {
		c, err := net.ListenPacket(k.Network, k.Address)
		if err != nil {
			return nil, err
		}
		s.udp = newPacket(s, c.(*net.UDPConn), nil)
	} else {
		l, err := net.Listen(k.Network, k.Address)
		if err != nil {
			return nil, err
		}
		s.tcp = l
	}
	registry.live[s] = true
	return s, nil
}

func Listen(network, address string) (net.Listener, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return net.Listen(network, address)
	}
	s, err := open(key{network, address}, false)
	if err != nil {
		return nil, err
	}
	return s, nil
}
func ListenPacket(network, address string) (net.PacketConn, error) {
	if network != "udp" && network != "udp4" && network != "udp6" {
		return net.ListenPacket(network, address)
	}
	s, err := open(key{network, address}, true)
	if err != nil {
		return nil, err
	}
	return s.udp, nil
}
func (s *socket) Addr() net.Addr { return s.tcp.Addr() }
func (s *socket) Accept() (net.Conn, error) {
	if s.gate != nil {
		select {
		case <-s.done:
			return nil, net.ErrClosed
		case <-s.gate:
		}
	}
	return s.tcp.Accept()
}
func (s *socket) Close() error {
	registry.Lock()
	defer registry.Unlock()
	return s.closeLocked()
}
func (s *socket) closeLocked() error {
	if !registry.live[s] {
		return nil
	}
	delete(registry.live, s)
	close(s.done)
	if registry.gate != nil {
		registry.invalid = true
	}
	if s.udp != nil {
		return s.udp.stop()
	}
	return s.tcp.Close()
}

// Transfer 持有导出的副本。调用方将 Files 接在 fd 3 控制通道后面，
// Start 后等子代 Ready 再 Commit，失败则先终止子代再 Abort。
type Transfer struct {
	Files     []*os.File
	Manifest  string
	sockets   map[*socket]*os.File
	committed bool
}

func Export() (*Transfer, error) {
	registry.Lock()
	defer registry.Unlock()
	if registry.pending != nil || registry.gate != nil {
		return nil, errors.New("handoff: 正在交接")
	}
	t := &Transfer{sockets: make(map[*socket]*os.File)}
	entries := []entry{}
	for s := range registry.live {
		e := entry{Key: s.key}
		if err := t.add(s, &e); err != nil {
			t.release()
			return nil, err
		}
		entries = append(entries, e)
	}
	b, err := json.Marshal(entries)
	if err != nil {
		t.release()
		return nil, err
	}
	t.Manifest = string(b)
	registry.pending = t
	return t, nil
}

// File 返回的描述符经 exec 传递时可能清除共享的 O_NONBLOCK，导致交接失败后原监听无法关闭。
func duplicateSocket(conn syscall.Conn) (*os.File, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var fd int
	if e := raw.Control(func(orig uintptr) { fd, err = unix.FcntlInt(orig, unix.F_DUPFD_CLOEXEC, 0) }); e != nil {
		return nil, e
	}
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "listener"), nil
}

func (t *Transfer) add(s *socket, e *entry) error {
	if s.udp == nil {
		f, err := duplicateSocket(s.tcp.(*net.TCPListener))
		if err != nil {
			return err
		}
		e.Local = s.Addr().String()
		t.Files = append(t.Files, f)
		t.sockets[s] = nil
		return nil
	}
	if !s.udp.direct() {
		return errors.New("handoff: 上一代尚未排空")
	}
	f, err := duplicateSocket(s.udp.conn)
	if err != nil {
		return err
	}
	t.Files = append(t.Files, f)
	// SEQPACKET 保留包界，且对端退出时能读到 EOF，unixgram 没有后一项。
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return err
	}
	t.sockets[s] = os.NewFile(uintptr(pair[0]), "relay-out")
	t.Files = append(t.Files, os.NewFile(uintptr(pair[1]), "relay-in"))
	e.Local = s.udp.LocalAddr().String()
	return nil
}
func (t *Transfer) release() {
	for _, f := range t.Files {
		_ = f.Close()
	}
	for _, f := range t.sockets {
		if f != nil {
			_ = f.Close()
		}
	}
}
func (t *Transfer) Abort() {
	registry.Lock()
	defer registry.Unlock()
	if registry.pending == t && !t.committed {
		t.release()
		registry.pending = nil
	}
}
func (t *Transfer) Commit(promote func() error) error {
	registry.Lock()
	defer registry.Unlock()
	if t.committed {
		return nil
	}
	if registry.pending != t || len(t.sockets) != len(registry.live) {
		return errors.New("handoff: 监听集合已变更或交接已取消")
	}
	for s := range t.sockets {
		if !registry.live[s] {
			return fmt.Errorf("handoff: 监听已关闭 %v", s.key)
		}
	}
	// 在监听集合锁内完成最后一个可能失败的步骤，失败仍由旧代接客。
	if err := promote(); err != nil {
		return err
	}
	// 同组必须同时切流，否则新来源可能先被转发，再从另一端口登记为旧来源。
	locked := make(map[*packetFlows]bool)
	for s, out := range t.sockets {
		if out == nil {
			_ = s.closeLocked()
		} else {
			f := s.udp.flows
			if !locked[f] {
				f.Lock()
				locked[f] = true
			}
			s.udp.forward(out)
		}
	}
	for f := range locked {
		f.Unlock()
	}
	for _, f := range t.Files {
		_ = f.Close()
	}
	t.committed = true
	return nil
}

// Finish 先停止父代读，再关闭转发端；子代读完队列才直接读 UDP。
func (t *Transfer) Finish() error {
	registry.Lock()
	defer registry.Unlock()
	if !t.committed {
		return errors.New("handoff: 尚未切流")
	}
	if registry.pending != t {
		return nil
	}
	var err error
	for s := range t.sockets {
		err = errors.Join(err, s.closeLocked())
	}
	registry.pending = nil
	return err
}

// Import 仅接收父代通过可信控制路径提供的清单，fd 号由顺序确定。
func Import(manifest string) error {
	registry.Lock()
	defer registry.Unlock()
	if registry.gate != nil || len(registry.live) != 0 || registry.pending != nil {
		return errors.New("handoff: 必须在创建监听前导入")
	}
	var entries []entry
	if err := json.Unmarshal([]byte(manifest), &entries); err != nil {
		return err
	}
	if entries == nil {
		return errors.New("handoff: 缺少清单")
	}
	registry.gate = make(chan struct{})
	registry.invalid = false
	fd := 4
	take := func() *os.File { unix.CloseOnExec(fd); f := os.NewFile(uintptr(fd), "inherited"); fd++; return f }
	for _, e := range entries {
		s := &socket{key: e.Key, gate: registry.gate, done: make(chan struct{})}
		if err := s.restore(e.Local, take); err != nil {
			for old := range registry.live {
				_ = old.closeLocked()
			}
			registry.gate = nil
			return fmt.Errorf("handoff: %v: %w", e.Key, err)
		}
		registry.live[s] = true
	}
	return nil
}
func (s *socket) restore(local string, take func() *os.File) error {
	bad := errors.New("监听描述符与清单不符")
	switch s.Network {
	case "tcp", "tcp4", "tcp6":
		f := take()
		defer f.Close()
		if v, err := unix.GetsockoptInt(int(f.Fd()), unix.SOL_SOCKET, unix.SO_ACCEPTCONN); err != nil || v != 1 {
			return bad
		}
		l, err := net.FileListener(f)
		if err != nil {
			return err
		}
		if _, ok := l.(*net.TCPListener); !ok || l.Addr().String() != local {
			_ = l.Close()
			return bad
		}
		s.tcp = l
	case "udp", "udp4", "udp6":
		f, in := take(), take()
		defer f.Close()
		defer in.Close()
		if v, err := unix.GetsockoptInt(int(in.Fd()), unix.SOL_SOCKET, unix.SO_TYPE); err != nil || v != unix.SOCK_SEQPACKET {
			return bad
		}
		relay, err := net.FileConn(in)
		if err != nil {
			return err
		}
		pc, err := net.FilePacketConn(f)
		if err != nil {
			_ = relay.Close()
			return err
		}
		udp, ok := pc.(*net.UDPConn)
		if !ok || pc.LocalAddr().String() != local {
			_ = pc.Close()
			_ = relay.Close()
			return bad
		}
		s.udp = newPacket(s, udp, relay)
	default:
		return bad
	}
	return nil
}
func Ready() error { registry.Lock(); defer registry.Unlock(); return readyLocked() }
func readyLocked() error {
	if registry.gate == nil {
		return nil
	}
	if registry.invalid {
		return errors.New("handoff: 认领后监听已关闭")
	}
	for s := range registry.live {
		if !s.claimed {
			return fmt.Errorf("handoff: 未认领 %v", s.key)
		}
	}
	return nil
}
func Activate() error {
	registry.Lock()
	defer registry.Unlock()
	if err := readyLocked(); err != nil {
		return err
	}
	if registry.gate != nil {
		close(registry.gate)
		registry.gate = nil
	}
	return nil
}

//go:build linux

package udpbatch

import (
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
)

// captureNet 记下底层真实 UDP socket，供测试读它的缓冲大小。
type captureNet struct {
	transport.Net
	conn *net.UDPConn
}

func (n *captureNet) ListenUDP(network string, laddr *net.UDPAddr) (transport.UDPConn, error) {
	c, err := n.Net.ListenUDP(network, laddr)
	if udp, ok := c.(*net.UDPConn); ok {
		n.conn = udp
	}
	return c, err
}

// ICE 的 UDP socket 必须放大收发缓冲：高延迟下 SCTP 在途数据会冲满系统默认缓冲，丢包让吞吐塌陷。
func TestNetEnlargesSocketBuffers(t *testing.T) {
	raw, err := os.ReadFile("/proc/sys/net/core/rmem_max")
	if err != nil {
		t.Skip("读不到 rmem_max")
	}
	if max, _ := strconv.Atoi(strings.TrimSpace(string(raw))); max < socketBuffer {
		t.Skipf("系统 rmem_max=%d 小于目标缓冲，放不大", max)
	}
	inner, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	capture := &captureNet{Net: inner}
	conn, err := Net(capture).ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sc, err := capture.conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int
	if err := sc.Control(func(fd uintptr) {
		got, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	}); err != nil {
		t.Fatal(err)
	}
	if got < socketBuffer {
		t.Fatalf("SO_RCVBUF = %d，期望至少 %d", got, socketBuffer)
	}
}

// 系统 rmem_max 小于目标时，有权限（root）就强制设到目标；没权限则保持原样、不报错。
func TestRaiseBuffersForcesPastSystemCap(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("没有 CAP_NET_ADMIN 的普通用户只能保持原样")
	}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const want = 256 << 20 // 超过任何常见 rmem_max，普通 SetReadBuffer 一定被截断
	rcv, snd := raiseBuffers(c, want)
	if rcv < want || snd < want {
		t.Skipf("容器/沙箱不允许强制（rcv=%d snd=%d）", rcv, snd)
	}
}

func TestRaiseBuffersIgnoresNonSocket(t *testing.T) {
	if rcv, snd := raiseBuffers(struct{}{}, socketBuffer); rcv != 0 || snd != 0 {
		t.Fatalf("非 socket 应返回 0，得到 %d/%d", rcv, snd)
	}
}

package kernel

import (
	"math/rand/v2"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
)

// reservePort 给测试发一个端口号，由被测代码自己去 bind；TCP 与 UDP 此刻都空着。
//
// 被测代码自己 bind，测试没法一直占着端口，号码从发出到 bind 之间总有一段空窗。原先先
// Listen(":0") 取号再放掉：这个号来自内核的临时端口池，空窗里同进程别的测试一条出站连接的
// 本地端口、一次 Listen(":0") 都可能正好分到它（CI 的 race 里撞过：「端口 44043/TCP 已被本机
// 其他服务占用」）。现在从临时端口池以下的号段按进程轮转发号：内核不会自动分出这段的号，
// 本进程只在这里发号、不重复，空窗里就没人来抢。发号前各 bind 一下，跳过机器上别的服务常驻
// 占着的号。
//
// 号段在 Linux 缺省临时端口池（32768–60999）与 macOS、Windows 的（49152–65535）以下，
// 与 pdnd 里别的包的号段不重叠（go test ./... 时几个包的进程同时跑）：kernel 20000–29999、
// node 30000–30999、certs 31000–31999、release/acceptancepanel 32000–32767。起点随机，
// 同时跑两份本包测试时不从同一个号开始。
func reservePort(t testing.TB) int {
	t.Helper()
	for range testPortSpan {
		port := testPortBase + int(nextTestPort.Add(1)%testPortSpan)
		if portFree(port) {
			return port
		}
	}
	t.Fatal("测试号段里找不到 TCP 与 UDP 都空着的端口")
	return 0
}

const (
	testPortBase = 20000
	testPortSpan = 10000
)

var nextTestPort atomic.Uint64

func init() { nextTestPort.Store(rand.Uint64N(testPortSpan)) }

func portFree(port int) bool {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	tcp, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	defer tcp.Close()
	udp, err := net.ListenPacket("udp", addr)
	if err != nil {
		return false
	}
	return udp.Close() == nil
}

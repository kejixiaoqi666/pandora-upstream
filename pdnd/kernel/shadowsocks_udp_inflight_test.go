package kernel

// 经典 SS 与 SS2022 的 UDP：删人时在途的上行照样计费（会话收尾不等 hub 共用的读循环，
// 那一包的累加落在注销与退役之后）。用户与口令均为虚构值。

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

// gatedUDPPlane 的上游 socket：armed 之后的下一次 WriteTo 先关 entered 报到，等 release 关了
// 再返回「写出成功」，模拟读循环停在 WriteTo 返回与累加之间。
type gatedUDPPlane struct {
	ss2022TCPUDPPlane
	armed            atomic.Bool
	entered, release chan struct{}
}

func (p *gatedUDPPlane) ListenUDP(ctx context.Context, meta route.Meta, destination M.Socksaddr) (net.PacketConn, error) {
	pc, err := p.ss2022TCPUDPPlane.ListenUDP(ctx, meta, destination)
	if err != nil {
		return nil, err
	}
	return gatedPacketConn{PacketConn: pc, p: p}, nil
}

type gatedPacketConn struct {
	net.PacketConn
	p *gatedUDPPlane
}

func (c gatedPacketConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	if c.p.armed.CompareAndSwap(true, false) {
		close(c.p.entered)
		<-c.p.release
		return len(b), nil
	}
	return c.PacketConn.WriteTo(b, addr)
}

// ssInflightProto 是一种 SS 入站在这条用例里要用到的操作。
type ssInflightProto struct {
	name  string
	start func(t *testing.T, plane DataPlane, users ...core.User) ssInflightAdapter
}

type ssInflightAdapter struct {
	sessions  *userSessions
	delUsers  func([]string) error
	snapshot  func() ([]core.UserTraffic, error)
	client    func(uuid string) net.PacketConn
	roundTrip func(pc net.PacketConn, target net.Addr, payload string, timeout time.Duration) error
}

func ssInflightProtos() []ssInflightProto {
	method := "2022-blake3-aes-128-gcm"
	return []ssInflightProto{
		{"经典", func(t *testing.T, plane DataPlane, users ...core.User) ssInflightAdapter {
			a := startSSUDPAdapter(t, plane, users...)
			return ssInflightAdapter{&a.sessions, a.DelUsers, a.SnapshotTraffic,
				func(uuid string) net.PacketConn { return lifecycleSSUDPClient(t, a, uuid) }, lifecycleSSUDPRoundTrip}
		}},
		{"SS2022", func(t *testing.T, plane DataPlane, users ...core.User) ssInflightAdapter {
			a := startSS2022Adapter(t, method, plane, nil, users...)
			return ssInflightAdapter{&a.sessions, a.DelUsers, a.SnapshotTraffic,
				func(uuid string) net.PacketConn {
					return ss2022UDPTestClient(t, a, method, ss2022TestClientPSKs(a, uuid), nil)
				}, ss2022UDPRoundTrip}
		}},
	}
}

// SS / SS2022 的 UDP 上行在入站共用的读循环里执行，会话收尾（finishUDPSession）不等它：删人时
// 正在写上游的那一包，累加落在注销用户会话之后，什么时候落没有上限。这里让它卡在 WriteTo 里，
// 期间连取两次快照（第一次退役计数器；原先「空闲一轮才删」的版本第二次才删），放行后这一包
// 也要上报。
func TestSSUDPUplinkInFlightCountedAfterDelUser(t *testing.T) {
	for _, proto := range ssInflightProtos() {
		t.Run(proto.name, func(t *testing.T) {
			gone := core.User{ID: 8941, UUID: "ss-udp-inflight-gone"}
			other := core.User{ID: 8942, UUID: "ss-udp-inflight-other"}
			plane := &gatedUDPPlane{entered: make(chan struct{}), release: make(chan struct{})}
			a := proto.start(t, plane, gone, other)
			echoUDP := hy2EchoUDP(t)
			pc, otherPC := a.client(gone.UUID), a.client(other.UUID)
			head, tail := "inflight-head", "inflight-tail-packet"
			if err := a.roundTrip(pc, echoUDP, head, 2*time.Second); err != nil {
				t.Fatalf("UDP 往返：%v", err)
			}
			if err := a.roundTrip(otherPC, echoUDP, "other-warmup", 2*time.Second); err != nil {
				t.Fatalf("另一个用户的 UDP 往返：%v", err)
			}
			plane.armed.Store(true)
			if _, err := pc.WriteTo([]byte(tail), echoUDP); err != nil {
				t.Fatal(err)
			}
			select {
			case <-plane.entered:
			case <-time.After(2 * time.Second):
				close(plane.release)
				t.Fatal("第二包 2 秒内没写到上游")
			}
			if err := a.delUsers([]string{gone.UUID}); err != nil {
				close(plane.release)
				t.Fatal(err)
			}
			if ok, why := waitFor(3*time.Second, func() (bool, string) {
				n := userCounterRefs(a.sessions, gone.ID)
				return n == 0, fmt.Sprintf("refs=%d", n)
			}); !ok {
				close(plane.release)
				t.Fatalf("删人后用户会话没注销：%s", why)
			}
			var got []core.UserTraffic
			for range 2 { // 放行之前连取两次：计数器已退役、从表里删掉
				tr, err := a.snapshot()
				if err != nil {
					close(plane.release)
					t.Fatal(err)
				}
				got = append(got, tr...)
			}
			close(plane.release)
			// 读循环只有一个：另一个用户的包能往返，说明卡住的那一包已经做完累加。
			if err := a.roundTrip(otherPC, echoUDP, "other-after", 2*time.Second); err != nil {
				t.Fatalf("放行后另一个用户的 UDP 往返：%v", err)
			}
			tr, err := a.snapshot()
			if err != nil {
				t.Fatal(err)
			}
			var up, down int64
			for _, x := range append(got, tr...) {
				if x.ID == gone.ID {
					up, down = up+x.Upload, down+x.Download
				}
			}
			if want := int64(len(head) + len(tail)); up != want || down != int64(len(head)) {
				t.Fatalf("删人时在途的上行没记上：上行 %d 下行 %d，期望 %d / %d", up, down, want, len(head))
			}
		})
	}
}

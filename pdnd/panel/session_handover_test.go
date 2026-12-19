package panel

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// 热升级交接出来的新进程第一次连面板卡住（12-16 生产：12 秒内一次重试都没有、交接被取消）：
// 交接期限内要换通道再试、拿到 Welcome，并且记录说得清第一次卡在哪一步。
func TestHandoverRetriesStuckFirstAttempt(t *testing.T) {
	const within = 2 * time.Second
	for _, tc := range []struct {
		mode, stuckAt string
	}{
		{"TCP 没回", "拨号 " + testGRPCAddr},
		{"TLS 不动", "TLS"},
		{"收了 Hello 不回 Welcome", "等 Welcome"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			pki := newTestPKI(t)
			id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
			var streams atomic.Int32
			fc := newFakeControl(func(st *fakeStream) error {
				if streams.Add(1) == 1 && tc.stuckAt == "等 Welcome" {
					<-st.done
					return nil
				}
				if err := st.SendWelcome(60, 30); err != nil {
					return err
				}
				<-st.done
				return nil
			})
			var dials atomic.Int32
			start := time.Now()
			s, _, _ := newMultiFixture(t, pki, id, fc, func(o *SessionOptions) {
				o.HandoverWithin = within
				inner := o.Dialer
				o.Dialer = func(ctx context.Context, addr string) (net.Conn, error) {
					if addr == testGRPCAddr && dials.Add(1) == 1 {
						switch tc.stuckAt {
						case "拨号 " + testGRPCAddr:
							<-ctx.Done()
							return nil, ctx.Err()
						case "TLS":
							c, _ := net.Pipe() // 对端不读不写
							return c, nil
						}
					}
					return inner(ctx, addr)
				}
			})
			select {
			case ev := <-s.Events():
				if ev.Kind != EventWelcome {
					t.Fatalf("第一个事件 %d", ev.Kind)
				}
			case <-time.After(within):
				t.Fatalf("交接期限 %s 内没拿到 Welcome：%s", within, s.HandoverReport())
			}
			if took := time.Since(start); took >= within {
				t.Fatalf("用了 %s", took)
			}
			report := s.HandoverReport()
			first, second, ok := strings.Cut(report, "；")
			if !ok || !strings.Contains(first, "第 1 次 grpc") || !strings.Contains(first, tc.stuckAt+" ") || !strings.Contains(first, "卡在这一步") {
				t.Fatalf("第一次建流的记录说不清卡在哪：%s", report)
			}
			if !strings.Contains(second, "第 2 次 websocket") || strings.Contains(second, "卡在") {
				t.Fatalf("第二次应在 WebSocket 上成功：%s", report)
			}
			if s.Transport() != TransportWebSocket {
				t.Fatalf("Transport()=%s", s.Transport())
			}
		})
	}
}

// 没配备用通道时，交接期限内在 gRPC 上重试。
func TestHandoverRetriesGRPCWithoutChannels(t *testing.T) {
	const within = 2 * time.Second
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	var streams atomic.Int32
	fc := newFakeControl(func(st *fakeStream) error {
		if streams.Add(1) > 1 {
			if err := st.SendWelcome(60, 30); err != nil {
				return err
			}
		}
		<-st.done
		return nil
	})
	s, _, _ := newSessionFixture(t, pki, id, fc, func(o *SessionOptions) { o.HandoverWithin = within })
	select {
	case ev := <-s.Events():
		if ev.Kind != EventWelcome {
			t.Fatalf("第一个事件 %d", ev.Kind)
		}
	case <-time.After(within):
		t.Fatalf("交接期限内没拿到 Welcome：%s", s.HandoverReport())
	}
	if r := s.HandoverReport(); !strings.Contains(r, "第 2 次 grpc") {
		t.Fatal(r)
	}
	if h := fc.firstHello(1); h.GetTransport() != nodev1.Transport_TRANSPORT_GRPC {
		t.Fatal(h)
	}
}

// stallConn 在 stall 置位后的写一直卡着，直到连接被关掉（对端不收、TCP 窗口为零时就是这样）。
type stallConn struct {
	net.Conn
	stall  *atomic.Bool
	closed chan struct{}
	once   func()
}

func (c *stallConn) Write(p []byte) (int, error) {
	if c.stall.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *stallConn) Close() error { c.once(); return c.Conn.Close() }

// WebSocket 两层握手都过了、写 Hello 卡住：流的 ctx 一取消（单次建流到点）写就要返回，否则交接期限被这一次耗光、轮不到下一条通道。
func TestWebSocketSendUnblocksOnCancel(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	_, addr := startFakeChannel(t, pki, newHandoffControl())
	var stall atomic.Bool
	s, err := NewSession(SessionOptions{
		Address: testGRPCAddr, Identity: id, Channels: []Channel{{Kind: TransportWebSocket, Address: testChannelAddr}},
		Applied: func() ([]*nodev1.AppliedConfig, []*nodev1.AppliedUsers) { return nil, nil },
		Dialer: func(ctx context.Context, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr.String())
			if err != nil {
				return nil, err
			}
			closed := make(chan struct{})
			var done atomic.Bool
			return &stallConn{Conn: c, stall: &stall, closed: closed, once: func() {
				if done.CompareAndSwap(false, true) {
					close(closed)
				}
			}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := s.transports[TransportWebSocket].Open(ctx, "req-stall")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	stall.Store(true)
	sent := make(chan error, 1)
	go func() {
		sent <- stream.Send(&nodev1.SessionRequest{Body: &nodev1.SessionRequest_Hello{Hello: &nodev1.Hello{}}})
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-sent:
		if err == nil {
			t.Fatal("写卡住时 Send 不应成功")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("流的 ctx 取消后 Send 仍卡着")
	}
}

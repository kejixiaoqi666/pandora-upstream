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

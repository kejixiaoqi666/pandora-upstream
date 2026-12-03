package panel

// 三种通道互备：WebSocket / HTTPS 长轮询上跑完整会话；gRPC 连不上时按次数换通道；
// 面板下发的优先序落盘；备用通道上探到优先通道恢复就换回；帧通道的 Reenroll 状态帧当 Tombstone。

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestParseChannels(t *testing.T) {
	chs, err := ParseChannels(" ws=panel.example.test, https=panel.example.test:9444 ")
	if err != nil {
		t.Fatal(err)
	}
	want := []Channel{
		{Kind: TransportWebSocket, Address: "panel.example.test:9444"},
		{Kind: TransportHTTPS, Address: "panel.example.test:9444"},
	}
	if len(chs) != 2 || chs[0] != want[0] || chs[1] != want[1] {
		t.Fatalf("解析结果 %+v", chs)
	}
	cdn, err := ParseChannels("wscdn=cdn.example.test:443")
	if err != nil || len(cdn) != 1 || cdn[0].Kind != TransportWebSocket || !cdn[0].ViaCDN || cdn[0].Address != "cdn.example.test:443" {
		t.Fatalf("wscdn 解析不对：%+v %v", cdn, err)
	}
	if got, err := ParseChannels(""); err != nil || got != nil {
		t.Fatalf("空串应得 nil：%v %v", got, err)
	}
	// ws 与 wscdn 都是 WebSocket 通道，只能二选一
	for _, bad := range []string{"ws", "ftp=x:1", "ws=a:1,ws=b:1", "ws=a:1,wscdn=b:1", "https=https://x", "ws=foo:bar:1"} {
		if _, err := ParseChannels(bad); err == nil {
			t.Errorf("%q 应报错", bad)
		}
	}
}

func TestHelloConfiguredTransports(t *testing.T) {
	for _, tc := range []struct {
		name     string
		channels []Channel
		want     []nodev1.Transport
	}{
		{"只有 gRPC", nil, []nodev1.Transport{nodev1.Transport_TRANSPORT_GRPC}},
		{"两种备用", []Channel{{Kind: TransportWebSocket, Address: "panel.example.test:9444"}, {Kind: TransportHTTPS, Address: "panel.example.test:9444"}}, []nodev1.Transport{nodev1.Transport_TRANSPORT_GRPC, nodev1.Transport_TRANSPORT_WEBSOCKET, nodev1.Transport_TRANSPORT_HTTPS}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{transports: map[Transport]transport{TransportGRPC: nil}, o: SessionOptions{
				Applied: func() ([]*nodev1.AppliedConfig, []*nodev1.AppliedUsers) { return nil, nil },
				Host:    func() *nodev1.HostInfo { return &nodev1.HostInfo{} },
			}}
			for _, ch := range tc.channels {
				s.transports[ch.Kind] = nil
			}
			got := s.hello(TransportGRPC).GetConfiguredTransports()
			if !slices.Equal(got, tc.want) {
				t.Fatalf("configured_transports=%v，想要 %v", got, tc.want)
			}
		})
	}
}

// 会话走 WebSocket：Hello.transport 报 websocket，心跳与流量 ack 照常。
func TestSessionOverWebSocket(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	s, _, _ := newMultiFixture(t, pki, id, fc, func(o *SessionOptions) {
		o.TransportOrder = []Transport{TransportWebSocket, TransportGRPC}
	})
	roundTrip(t, s, fc, nodev1.Transport_TRANSPORT_WEBSOCKET)
}

// 会话走 HTTPS 长轮询：open 带 Hello，send / recv 搬消息。
func TestSessionOverHTTPS(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	s, _, _ := newMultiFixture(t, pki, id, fc, func(o *SessionOptions) {
		o.TransportOrder = []Transport{TransportHTTPS, TransportGRPC}
	})
	roundTrip(t, s, fc, nodev1.Transport_TRANSPORT_HTTPS)
}

// 面板重启时长轮询 open 被掐断（客户端拿到 EOF）：会话要按退避重连，不能卡在等会话号的 Recv 里
// （11-13 线上一台节点因此在面板重启后再没连回，直到重启进程）。
func TestSessionHTTPSOpenEOFReconnects(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	s, _, ch := newMultiFixture(t, pki, id, fc, func(o *SessionOptions) {
		o.TransportOrder = []Transport{TransportHTTPS, TransportGRPC}
		o.Rand = func(int64) int64 { return 0 }
	})
	st := fc.takeStream(t, 5*time.Second)
	if err := st.SendWelcome(60, 30); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, s, EventWelcome)
	ch.dropOpens.Store(1)
	st.end()
	st = fc.takeStream(t, 10*time.Second)
	if st.HelloMsg.GetTransport() != nodev1.Transport_TRANSPORT_HTTPS {
		t.Fatalf("Hello.transport=%v，想要仍在 HTTPS 上重连", st.HelloMsg.GetTransport())
	}
	st.end()
}

// roundTrip 在当前通道上走一遍：Welcome → 心跳 → 流量 → ack。
func roundTrip(t *testing.T, s *Session, fc *fakeControl, want nodev1.Transport) {
	t.Helper()
	st := fc.takeStream(t, 5*time.Second)
	if st.HelloMsg.GetTransport() != want {
		t.Fatalf("Hello.transport=%v，想要 %v", st.HelloMsg.GetTransport(), want)
	}
	if got := st.HelloMsg.GetConfiguredTransports(); !slices.Equal(got, []nodev1.Transport{nodev1.Transport_TRANSPORT_GRPC, nodev1.Transport_TRANSPORT_WEBSOCKET, nodev1.Transport_TRANSPORT_HTTPS}) {
		t.Fatalf("Hello.configured_transports=%v", got)
	}
	if err := st.SendWelcome(60, 30); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, s, EventWelcome)
	if !s.SendHeartbeat(&nodev1.Heartbeat{Metrics: &nodev1.HostMetrics{CpuBp: 7}}) {
		t.Fatal("SendHeartbeat 应成功")
	}
	if hb := st.Expect(t, "Heartbeat").(*nodev1.Heartbeat); hb.GetMetrics().GetCpuBp() != 7 {
		t.Fatal("心跳内容不一致")
	}
	if !s.SendTraffic(&nodev1.TrafficReport{ReportId: "r-1"}) {
		t.Fatal("SendTraffic 应成功")
	}
	st.Expect(t, "Traffic")
	if err := st.SendTrafficAck("r-1"); err != nil {
		t.Fatal(err)
	}
	if ev := nextEvent(t, s, EventTrafficAck); ev.ReportID != "r-1" {
		t.Fatalf("ack report_id=%q", ev.ReportID)
	}
	if s.Transport() != transportOf(want) {
		t.Fatalf("Transport()=%s", s.Transport())
	}
	st.end()
}

// gRPC 连不上：连续两条流失败后换到 WebSocket，Hello 报 websocket；换通道时退避不复位。
func TestSessionSwitchesToBackupWhenGRPCDown(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	s, rd, _ := newMultiFixture(t, pki, id, fc, func(o *SessionOptions) {
		// 退避随机源给 0：1s、2s；两次失败后换通道，第三次建流在 WebSocket 上
		o.Rand = func(int64) int64 { return 0 }
	})
	// fixture 里 Run 已经起了，第一条流可能已经拨通 gRPC；这里只断言最终落到 WebSocket
	rd.setGRPCDown(true)
	deadline := time.Now().Add(15 * time.Second)
	for {
		st := fc.takeStream(t, 10*time.Second)
		if st.HelloMsg.GetTransport() == nodev1.Transport_TRANSPORT_WEBSOCKET {
			if err := st.SendWelcome(60, 30); err != nil {
				t.Fatal(err)
			}
			nextEvent(t, s, EventWelcome)
			if s.Transport() != TransportWebSocket {
				t.Fatalf("Transport()=%s", s.Transport())
			}
			st.end()
			return
		}
		// 还在 gRPC 上（第一条流抢在封锁之前）：结束它让会话重连
		st.end()
		if time.Now().After(deadline) {
			t.Fatal("没有切到 WebSocket")
		}
	}
}

// Welcome 带 transport_policy：优先序换成面板给的并落盘；当前这条流不断。
func TestSessionWelcomePolicyPersists(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	policy := filepath.Join(t.TempDir(), "transport.json")
	s, _, _ := newMultiFixture(t, pki, id, fc, func(o *SessionOptions) { o.PolicyFile = policy })
	st := fc.takeStream(t, 5*time.Second)
	err := st.Send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_Welcome{Welcome: &nodev1.Welcome{
		SessionId: "sess-p",
		TransportPolicy: &nodev1.TransportPolicy{Order: []nodev1.Transport{
			nodev1.Transport_TRANSPORT_HTTPS, nodev1.Transport_TRANSPORT_WEBSOCKET, nodev1.Transport_TRANSPORT_GRPC,
		}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	nextEvent(t, s, EventWelcome)
	if !s.SendHeartbeat(&nodev1.Heartbeat{}) {
		t.Fatal("策略换了不该断流")
	}
	st.Expect(t, "Heartbeat")
	if s.Transport() != TransportGRPC {
		t.Fatalf("在用通道不该变：%s", s.Transport())
	}
	raw, err := os.ReadFile(policy)
	if err != nil {
		t.Fatal(err)
	}
	var f transportPolicyFile
	if json.Unmarshal(raw, &f) != nil || !slices.Equal(f.Order, []Transport{TransportHTTPS, TransportWebSocket, TransportGRPC}) {
		t.Fatalf("落盘的优先序：%s", raw)
	}
	st.end()

	// 新会话读回落盘的优先序，从 HTTPS 开始
	s2, err := NewSession(SessionOptions{Address: testGRPCAddr, Identity: id, PolicyFile: policy,
		Channels: []Channel{{Kind: TransportHTTPS, Address: testChannelAddr}},
		Applied:  func() ([]*nodev1.AppliedConfig, []*nodev1.AppliedUsers) { return nil, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if s2.Transport() != TransportHTTPS {
		t.Fatalf("读回的优先序应从 https 开始：%s", s2.Transport())
	}
	// 面板只列了一部分：缺的补在末尾；配置里没有 websocket 时跳过它
	s3, _ := NewSession(SessionOptions{Address: testGRPCAddr, Identity: id,
		TransportOrder: []Transport{TransportWebSocket, TransportHTTPS},
		Applied:        func() ([]*nodev1.AppliedConfig, []*nodev1.AppliedUsers) { return nil, nil }})
	if s3.Transport() != TransportGRPC {
		t.Fatalf("没配 ws / https 时只能用 gRPC：%s", s3.Transport())
	}
}

// 在备用通道上稳定后探到 gRPC 恢复：断掉这条流，立刻在 gRPC 上重建。
func TestSessionReturnsToPrimaryWhenProbeSucceeds(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	s, rd, _ := newMultiFixture(t, pki, id, fc, func(o *SessionOptions) {
		o.TransportOrder = []Transport{TransportGRPC, TransportWebSocket}
		o.PrimaryProbe = 300 * time.Millisecond
		o.Rand = func(int64) int64 { return 0 }
	})
	rd.setGRPCDown(true)
	// 等到落在 WebSocket 上
	var st *fakeStream
	for {
		st = fc.takeStream(t, 10*time.Second)
		if st.HelloMsg.GetTransport() == nodev1.Transport_TRANSPORT_WEBSOCKET {
			break
		}
		st.end()
	}
	if err := st.SendWelcome(60, 30); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, s, EventWelcome)
	// 探测应失败、流继续活着
	time.Sleep(700 * time.Millisecond)
	if !s.SendHeartbeat(&nodev1.Heartbeat{}) {
		t.Fatal("gRPC 还没恢复时不该断流")
	}
	st.Expect(t, "Heartbeat")
	rd.setGRPCDown(false)
	ev := nextEvent(t, s, EventDisconnected)
	if !errors.Is(ev.Err, errPrimaryBack) {
		t.Fatalf("断流原因应是换回优先通道：%v", ev.Err)
	}
	st.end()
	next := fc.takeStream(t, 5*time.Second)
	if next.HelloMsg.GetTransport() != nodev1.Transport_TRANSPORT_GRPC {
		t.Fatalf("换回后应走 gRPC：%v", next.HelloMsg.GetTransport())
	}
	if err := next.SendWelcome(60, 30); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, s, EventWelcome)
	next.end()
}

// 备用通道上的流中途断了又在备用通道上重建：探测计时按会话算，不随新流清零（B13：11-11 演练里
// 面板要求重连把探测推迟了一整个周期，解封后约 18 分钟才回 gRPC）。
func TestSessionPrimaryProbeSurvivesBackupReconnect(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	const every = time.Second
	s, rd, _ := newMultiFixture(t, pki, id, fc, func(o *SessionOptions) {
		o.TransportOrder = []Transport{TransportGRPC, TransportWebSocket}
		o.PrimaryProbe = every
		o.Rand = func(int64) int64 { return 0 }
	})
	rd.setGRPCDown(true)
	var st *fakeStream
	for {
		st = fc.takeStream(t, 10*time.Second)
		if st.HelloMsg.GetTransport() == nodev1.Transport_TRANSPORT_WEBSOCKET {
			break
		}
		st.end()
	}
	if err := st.SendWelcome(60, 30); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, s, EventWelcome)
	firstWelcome := time.Now()
	// 周期过去 70% 时这条流断了，在 WebSocket 上重建
	time.Sleep(every * 7 / 10)
	st.end()
	nextEvent(t, s, EventDisconnected)
	st = fc.takeStream(t, 5*time.Second)
	if st.HelloMsg.GetTransport() != nodev1.Transport_TRANSPORT_WEBSOCKET {
		t.Fatalf("断流后应仍在 WebSocket 上重建：%v", st.HelloMsg.GetTransport())
	}
	if err := st.SendWelcome(60, 30); err != nil {
		t.Fatal(err)
	}
	nextEvent(t, s, EventWelcome)
	rd.setGRPCDown(false)
	ev := nextEvent(t, s, EventDisconnected)
	if !errors.Is(ev.Err, errPrimaryBack) {
		t.Fatalf("断流原因应是换回优先通道：%v", ev.Err)
	}
	// 按会话计时应在第一次 Welcome 后约 1 个周期探到；按流计时要到约 1.7 个周期
	if took := time.Since(firstWelcome); took > every*14/10 {
		t.Fatalf("重建流把探测计时清零了：第一次 Welcome 后 %v 才换回", took)
	}
	st.end()
	next := fc.takeStream(t, 5*time.Second)
	if next.HelloMsg.GetTransport() != nodev1.Transport_TRANSPORT_GRPC {
		t.Fatalf("换回后应走 gRPC：%v", next.HelloMsg.GetTransport())
	}
	next.end()
}

// 帧通道上面板回 Reenroll 状态帧：与 gRPC 的 PermissionDenied + trailer 同样当 Tombstone，Run 停止重连。
func TestSessionWSReenrollStatusStopsReconnecting(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	ch, addr := startFakeChannel(t, pki, fc)
	ch.reject = &framing.Status{Code: framing.CodeReenroll, Reason: "identity revoked"}
	rd := &routeDialer{channel: addr}
	opts := SessionOptions{
		Address: testGRPCAddr, Identity: id, Dialer: rd.dial,
		Channels:       []Channel{{Kind: TransportWebSocket, Address: testChannelAddr}},
		TransportOrder: []Transport{TransportWebSocket},
		Applied:        func() ([]*nodev1.AppliedConfig, []*nodev1.AppliedUsers) { return nil, nil },
	}
	s, err := NewSession(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- s.Run(ctx) }()
	if ev := nextEvent(t, s, EventTombstone); ev.Reason != "reenroll_required" {
		t.Fatalf("Tombstone 原因：%q", ev.Reason)
	}
	select {
	case err := <-errc:
		if !errors.Is(err, ErrTombstoned) {
			t.Fatalf("Run 应返回 ErrTombstoned：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run 没停")
	}
}

// gRPC 接入不通时经 HTTPS、WebSocket 接入；两条路也都按 CA 指纹校验、同一个 request_id。
func TestEnrollFallsBackToChannels(t *testing.T) {
	for _, kind := range []Transport{TransportHTTPS, TransportWebSocket} {
		t.Run(string(kind), func(t *testing.T) {
			pki := newTestPKI(t)
			serverID := newServerID()
			fake := &fakeEnroll{t: t, pki: pki, serverID: serverID, byReqID: map[string][]byte{}}
			ch, addr := startFakeChannel(t, pki, newHandoffControl())
			ch.enroll = func(req *nodev1.EnrollRequest) (*nodev1.EnrollResponse, *framing.Status) {
				res, err := fake.Enroll(context.Background(), req)
				if err != nil {
					return nil, &framing.Status{Code: framing.CodeEnrollDenied, Reason: err.Error()}
				}
				return res, nil
			}
			rd := &routeDialer{channel: addr, grpcDown: true}
			opts := enrollOpts(t, pki, rd.dial, t.TempDir(), "tok-fallback")
			opts.Channels = []Channel{{Kind: kind, Address: testChannelAddr}}
			id, err := Enroll(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if id.ServerID() != serverID || fake.requestCount() != 1 {
				t.Fatalf("server id %s，请求数 %d", id.ServerID(), fake.requestCount())
			}
			if fake.snapshotRequests()[0].GetToken() != "tok-fallback" {
				t.Fatal("令牌没送到")
			}
		})
	}
}

// 备用通道的面板 CA 指纹对不上：握手就失败、令牌不发出。
func TestEnrollChannelRejectsWrongFingerprint(t *testing.T) {
	pki := newTestPKI(t)
	other := newTestPKI(t)
	called := false
	ch, addr := startFakeChannel(t, pki, newHandoffControl())
	ch.enroll = func(*nodev1.EnrollRequest) (*nodev1.EnrollResponse, *framing.Status) {
		called = true
		return nil, &framing.Status{Code: framing.CodeEnrollDenied, Reason: "x"}
	}
	rd := &routeDialer{channel: addr, grpcDown: true}
	opts := enrollOpts(t, pki, rd.dial, t.TempDir(), "tok-wrong")
	opts.CAFingerprint = other.fingerprint
	opts.Channels = []Channel{{Kind: TransportHTTPS, Address: testChannelAddr}, {Kind: TransportWebSocket, Address: testChannelAddr}}
	if _, err := Enroll(context.Background(), opts); err == nil {
		t.Fatal("指纹不符应失败")
	}
	if called {
		t.Fatal("指纹不符不该把令牌发出去")
	}
}

// codeEnroll 是只会回一种 gRPC 错误码的接入服务，记被调了几次。
type codeEnroll struct {
	nodev1.UnimplementedEnrollmentServiceServer
	code  codes.Code
	calls atomic.Int32
}

func (e *codeEnroll) Enroll(context.Context, *nodev1.EnrollRequest) (*nodev1.EnrollResponse, error) {
	e.calls.Add(1)
	return nil, status.Error(e.code, "模拟面板的回答")
}

// 接入只在连不上（拨号失败、Unavailable、超时）时换下一条通道。面板明确回答了（拒绝、限频、请求不合法），
// 换条路问的还是同一个面板，后面的通道不再试，令牌不多发一遍。
func TestEnrollFallsBackOnlyWhenUnreachable(t *testing.T) {
	const grpcDown = codes.OK // 表里用它表示 gRPC 拨号直接失败
	cases := []struct {
		name      string
		grpc      codes.Code
		firstChan framing.Code // HTTPS 通道（第一条）回的状态帧；0 = 正常签发
		wantChan  int32        // 两条备用通道一共收到几次接入请求
	}{
		{"gRPC 拒绝令牌", codes.PermissionDenied, 0, 0},
		{"gRPC 限频", codes.ResourceExhausted, 0, 0},
		{"gRPC 请求不合法", codes.InvalidArgument, 0, 0},
		{"gRPC 不可用", codes.Unavailable, 0, 1},
		{"gRPC 超时", codes.DeadlineExceeded, 0, 1},
		{"gRPC 连不上、HTTPS 拒绝", grpcDown, framing.CodeEnrollDenied, 1},
		{"gRPC 连不上、HTTPS 限频", grpcDown, framing.CodeRateLimited, 1},
		{"gRPC 连不上、HTTPS 不可用", grpcDown, framing.CodeUnavailable, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pki := newTestPKI(t)
			fake := &fakeEnroll{t: t, pki: pki, serverID: newServerID(), byReqID: map[string][]byte{}}
			ch, addr := startFakeChannel(t, pki, newHandoffControl())
			var chanCalls atomic.Int32
			ch.enroll = func(req *nodev1.EnrollRequest) (*nodev1.EnrollResponse, *framing.Status) {
				if chanCalls.Add(1) == 1 && tc.firstChan != 0 {
					return nil, &framing.Status{Code: tc.firstChan, Reason: "模拟面板的回答"}
				}
				res, err := fake.Enroll(context.Background(), req)
				if err != nil {
					return nil, &framing.Status{Code: framing.CodeEnrollDenied, Reason: err.Error()}
				}
				return res, nil
			}
			rd := &routeDialer{channel: addr, grpcDown: tc.grpc == grpcDown}
			grpcSrv := &codeEnroll{code: tc.grpc}
			if tc.grpc != grpcDown {
				rd.grpc = startFakeGRPC(t, pki.serverTLS(t, "127.0.0.1"), grpcSrv, nil)
			}
			opts := enrollOpts(t, pki, rd.dial, t.TempDir(), "tok-fallback-rule")
			opts.Channels = []Channel{{Kind: TransportHTTPS, Address: testChannelAddr}, {Kind: TransportWebSocket, Address: testChannelAddr}}
			_, err := Enroll(context.Background(), opts)
			if got := chanCalls.Load(); got != tc.wantChan {
				t.Fatalf("备用通道收到 %d 次接入请求，应为 %d（err=%v）", got, tc.wantChan, err)
			}
			if wantOK := tc.wantChan > 0 && (tc.firstChan == 0 || tc.firstChan == framing.CodeUnavailable); (err == nil) != wantOK {
				t.Fatalf("接入结果 err=%v，应成功=%v", err, wantOK)
			}
			if tc.grpc != grpcDown && grpcSrv.calls.Load() != 1 {
				t.Fatalf("gRPC 接入被调 %d 次，应为 1", grpcSrv.calls.Load())
			}
		})
	}
}

// 面板通道的 HTTP 客户端不跟随跳转：CDN 或中间设备回 307 时，接入令牌与会话请求不会被原样重发到它指定的路径，
// 3xx 当失败处理。
func TestPanelHTTPClientsDoNotFollowRedirects(t *testing.T) {
	pki := newTestPKI(t)
	var followed atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { followed.Add(1) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	lis, err := tls.Listen("tcp", "127.0.0.1:0", pki.serverTLS(t, "127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })
	rd := &routeDialer{channel: lis.Addr(), grpcDown: true}

	for _, kind := range []Transport{TransportHTTPS, TransportWebSocket} {
		opts := enrollOpts(t, pki, rd.dial, t.TempDir(), "tok-redirect")
		opts.Channels = []Channel{{Kind: kind, Address: testChannelAddr}}
		if _, err := Enroll(context.Background(), opts); err == nil {
			t.Fatalf("%s 接入遇到跳转应失败", kind)
		}
	}
	// 会话的 WebSocket 升级与 HTTPS 长轮询共用这个客户端
	s := &Session{o: SessionOptions{Dialer: rd.dial}}
	resp, err := s.httpClient(testChannelAddr, pinnedTLSConfig("127.0.0.1", pki.fingerprint)).
		Post("https://"+testChannelAddr+pathPollOpen, contentFrames, strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("会话客户端应原样交回 307，实际 %d", resp.StatusCode)
	}
	if n := followed.Load(); n != 0 {
		t.Fatalf("跳转被跟随了 %d 次", n)
	}
}

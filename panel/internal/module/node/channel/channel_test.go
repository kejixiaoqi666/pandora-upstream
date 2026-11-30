package channel

// WebSocket 与 HTTPS 通道的端到端测试：真 TLS 监听（testpki 的 CA）、真 WebSocket 握手、内层 mTLS、帧编码。

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"go.uber.org/zap"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/module/node/wire"
	"github.com/aegispanel/aegis/internal/pkg/testpki"
	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

var testServerID = uuid.MustParse("0190a000-0000-7000-8000-000000000001")

const testHost = "node.example.test"

// fakeBackend 实现 service.SessionBackend：只记流量上报。
type fakeBackend struct {
	mu       sync.Mutex
	ingested []service.TrafficReport
	hellos   []service.Hello
}

func (f *fakeBackend) Rosters(context.Context, []uuid.UUID) (map[uuid.UUID][]service.NodeRoster, error) {
	return map[uuid.UUID][]service.NodeRoster{}, nil
}
func (f *fakeBackend) ServerConfigs(context.Context, []uuid.UUID) (map[uuid.UUID][]service.NodeConfigDoc, error) {
	return map[uuid.UUID][]service.NodeConfigDoc{}, nil
}
func (f *fakeBackend) IngestTraffic(_ context.Context, _ uuid.UUID, r service.TrafficReport, _ service.RosterMembership) error {
	f.mu.Lock()
	f.ingested = append(f.ingested, r)
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) IngestOnline(context.Context, uuid.UUID, []service.OnlineEntry, service.RosterMembership) error {
	return nil
}
func (f *fakeBackend) RenewCertificate(context.Context, uuid.UUID, *big.Int, []byte) ([]byte, []byte, error) {
	return []byte("CHAIN"), []byte("CA"), nil
}
func (f *fakeBackend) RecordHello(_ context.Context, _ uuid.UUID, h service.Hello, _ time.Time) error {
	f.mu.Lock()
	f.hellos = append(f.hellos, h)
	f.mu.Unlock()
	return nil
}
func (f *fakeBackend) RecordHeartbeat(context.Context, uuid.UUID, []service.NodeRuntime, *service.HostMetrics, time.Time) error {
	return nil
}
func (f *fakeBackend) RecordConfigAck(context.Context, uuid.UUID, service.ConfigAck, time.Time) error {
	return nil
}
func (f *fakeBackend) RecordUpgradeReport(context.Context, uuid.UUID, fleetsvc.UpgradeReport, time.Time) error {
	return nil
}

func (f *fakeBackend) lastHello() (service.Hello, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.hellos) == 0 {
		return service.Hello{}, false
	}
	return f.hellos[len(f.hellos)-1], true
}

// fakeAuth 实现 wire.Authorizer：err 非空时每次都拒。实例号缺省等于 server_id（一台服务器一台机器）；
// instances 按证书序列号另指实例号，用来摆「同一台服务器下的两台机器」。
type fakeAuth struct {
	mu        sync.Mutex
	err       error
	instances map[string]uuid.UUID
}

func (f *fakeAuth) AuthorizeInstance(_ context.Context, serverID uuid.UUID, serial *big.Int) (uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id, ok := f.instances[serial.String()]; ok {
		return id, f.err
	}
	return serverID, f.err
}

// fakeEnroller 实现 wire.Enroller。
type fakeEnroller struct {
	err    error
	mu     sync.Mutex
	viaCDN []bool // 每次接入的 ViaProxy
}

func (f *fakeEnroller) Enroll(_ context.Context, in service.EnrollInput) (service.EnrollResult, error) {
	f.mu.Lock()
	f.viaCDN = append(f.viaCDN, in.ViaProxy)
	f.mu.Unlock()
	if f.err != nil {
		return service.EnrollResult{}, f.err
	}
	return service.EnrollResult{ServerID: testServerID, ChainPEM: []byte("CHAIN:" + in.Token), CAPEM: []byte("CA")}, nil
}

type testEnv struct {
	ca   *testpki.CA
	addr string
	sess *service.Sessions
	back *fakeBackend
	auth *fakeAuth
	srv  *Server
}

// startServer 起真 TLS 监听的通道服务端，返回地址与会话管理器。
func startServer(t *testing.T, enr *fakeEnroller, auth *fakeAuth) *testEnv {
	t.Helper()
	ca := testpki.New(t)
	back := &fakeBackend{}
	svc := service.New(nil, nil, nil, nil)
	m := service.NewSessionManager(back, nil, service.SessionOptions{TerminateGrace: time.Second, ShutdownBase: 100 * time.Millisecond, ShutdownSpread: 100 * time.Millisecond})
	svc.UseSessions(m)
	srv, err := newServer(Options{Addr: "127.0.0.1:0", PublicHost: testHost, CA: ca, Service: svc, Logger: zap.NewNop()},
		enr, auth, &wire.Driver{Svc: svc, Auth: auth})
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.ServeListener(lis) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return &testEnv{ca: ca, addr: lis.Addr().String(), sess: m, back: back, auth: auth, srv: srv}
}

// httpClient 是只信测试 CA、按 testHost 核对、可选出示客户端证书的 HTTP 客户端（HTTP/1.1）。
func (e *testEnv) httpClient(cert *tls.Certificate) *http.Client {
	tr := &http.Transport{
		TLSClientConfig: e.ca.ClientTLS(cert, testHost),
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", e.addr)
		},
		ForceAttemptHTTP2: false,
	}
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func (e *testEnv) url(path string) string { return "https://" + testHost + path }

// dialWS 建 WebSocket 并在上面完成内层 TLS（客户端出示 cert；nil 为不出示）。
func (e *testEnv) dialWS(t *testing.T, path string, cert *tls.Certificate) (*tls.Conn, *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "wss://"+testHost+path, &websocket.DialOptions{HTTPClient: e.httpClient(nil)})
	if err != nil {
		t.Fatalf("WebSocket 拨号：%v", err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	c.SetReadLimit(framing.MaxFrame + 64)
	nc := websocket.NetConn(context.Background(), c, websocket.MessageBinary)
	tc := tls.Client(nc, e.ca.ClientTLS(cert, testHost))
	if err := tc.HandshakeContext(ctx); err != nil {
		t.Fatalf("内层 TLS 握手：%v", err)
	}
	t.Cleanup(func() { _ = tc.Close(); _ = c.CloseNow() })
	return tc, c
}

func helloReq(seq uint64) *nodev1.SessionRequest {
	return &nodev1.SessionRequest{Seq: seq, Body: &nodev1.SessionRequest_Hello{Hello: &nodev1.Hello{
		AgentVersion: "test", Features: []string{"users_delta"}, Transport: nodev1.Transport_TRANSPORT_WEBSOCKET,
	}}}
}

func trafficReq(seq uint64, id string) *nodev1.SessionRequest {
	return &nodev1.SessionRequest{Seq: seq, Body: &nodev1.SessionRequest_Traffic{Traffic: &nodev1.TrafficReport{ReportId: id}}}
}

func readResp(t *testing.T, r io.Reader) (*nodev1.SessionResponse, *framing.Status) {
	t.Helper()
	var m nodev1.SessionResponse
	err := framing.Read(r, &m)
	var st *framing.Status
	if errors.As(err, &st) {
		return nil, st
	}
	if err != nil {
		t.Fatalf("读帧：%v", err)
	}
	return &m, nil
}

// WebSocket 会话：内层 mTLS 认出 server_id，Hello 换 Welcome，流量上报得到 ack，Hello 里记的通道是 websocket。
func TestWSSessionRoundTrip(t *testing.T) {
	env := startServer(t, &fakeEnroller{}, &fakeAuth{})
	cert := env.ca.ClientCert(t, testServerID)
	tc, _ := env.dialWS(t, PathWSSession, &cert)

	if err := framing.WriteMessage(tc, helloReq(1)); err != nil {
		t.Fatal(err)
	}
	welcome, st := readResp(t, tc)
	if st != nil || welcome.GetWelcome() == nil {
		t.Fatalf("期望 Welcome，得到 %v / %v", welcome, st)
	}
	if err := framing.WriteMessage(tc, trafficReq(2, "r-1")); err != nil {
		t.Fatal(err)
	}
	// 面板可能先发配置、名单（空），跳过直到 ack
	deadline := time.Now().Add(5 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("没等到 TrafficAck")
		}
		m, st := readResp(t, tc)
		if st != nil {
			t.Fatalf("流提前结束：%v", st)
		}
		if m.GetTrafficAck().GetReportId() == "r-1" {
			break
		}
	}
	h, ok := env.back.lastHello()
	if !ok || h.Transport != service.TransportWebSocket {
		t.Fatalf("Hello 的通道应记为 websocket：%+v", h)
	}
	if env.sess.Len() != 1 {
		t.Fatalf("应有一条会话：%d", env.sess.Len())
	}
}

// 内层没出示客户端证书：内层握手就失败（RequireAndVerifyClientCert），拿不到任何会话。
func TestWSSessionRequiresInnerClientCert(t *testing.T) {
	env := startServer(t, &fakeEnroller{}, &fakeAuth{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "wss://"+testHost+PathWSSession, &websocket.DialOptions{HTTPClient: env.httpClient(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	defer func() { _ = c.CloseNow() }()
	nc := websocket.NetConn(context.Background(), c, websocket.MessageBinary)
	tc := tls.Client(nc, env.ca.ClientTLS(nil, testHost))
	if err := tc.HandshakeContext(ctx); err == nil {
		// 握手阶段服务端在收到 Finished 之后才拒，客户端可能要到第一次读才看到错误
		_ = framing.WriteMessage(tc, helloReq(1))
		var m nodev1.SessionResponse
		if rerr := framing.Read(tc, &m); rerr == nil {
			t.Fatal("没有客户端证书不该拿到任何消息")
		}
	}
	if env.sess.Len() != 0 {
		t.Fatal("不该登记会话")
	}
}

// 身份已失效：鉴权回 Reenroll，节点收到状态帧 CodeReenroll（对应 gRPC 的 PermissionDenied + trailer）。
func TestWSSessionReenrollStatus(t *testing.T) {
	env := startServer(t, &fakeEnroller{}, &fakeAuth{err: service.ErrSessionRevoked})
	cert := env.ca.ClientCert(t, testServerID)
	tc, _ := env.dialWS(t, PathWSSession, &cert)
	_, st := readResp(t, tc)
	if st == nil || st.Code != framing.CodeReenroll {
		t.Fatalf("期望 Reenroll 状态帧：%v", st)
	}
}

// 同一实例第二条 WebSocket 流到来：旧流收到 Superseded 状态帧。
func TestWSSessionSuperseded(t *testing.T) {
	env := startServer(t, &fakeEnroller{}, &fakeAuth{})
	cert := env.ca.ClientCert(t, testServerID)
	first, _ := env.dialWS(t, PathWSSession, &cert)
	if err := framing.WriteMessage(first, helloReq(1)); err != nil {
		t.Fatal(err)
	}
	if w, st := readResp(t, first); st != nil || w.GetWelcome() == nil {
		t.Fatalf("第一条流应收到 Welcome：%v", st)
	}
	second, _ := env.dialWS(t, PathWSSession, &cert)
	if err := framing.WriteMessage(second, helloReq(1)); err != nil {
		t.Fatal(err)
	}
	if w, st := readResp(t, second); st != nil || w.GetWelcome() == nil {
		t.Fatalf("第二条流应收到 Welcome：%v", st)
	}
	_ = first.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		m, st := readResp(t, first)
		if st != nil {
			if st.Code != framing.CodeSuperseded {
				t.Fatalf("旧流应以 Superseded 结束：%v", st)
			}
			return
		}
		_ = m // 旧流上可能还有对齐消息
	}
}

// WebSocket 接入：内层只有服务端 TLS，一帧请求换一帧响应。
func TestWSEnroll(t *testing.T) {
	enr := &fakeEnroller{}
	env := startServer(t, enr, &fakeAuth{})
	tc, _ := env.dialWS(t, PathWSEnroll, nil)
	if err := framing.WriteMessage(tc, &nodev1.EnrollRequest{Token: "tok", RequestId: "r"}); err != nil {
		t.Fatal(err)
	}
	var res nodev1.EnrollResponse
	if err := framing.Read(tc, &res); err != nil {
		t.Fatal(err)
	}
	if res.GetServerId() != testServerID.String() || string(res.GetCertChainPem()) != "CHAIN:tok" {
		t.Fatalf("接入响应不对：%v", &res)
	}
	// WebSocket 可能经 CDN：对端地址不拿来回填服务器地址
	enr.mu.Lock()
	defer enr.mu.Unlock()
	if len(enr.viaCDN) != 1 || !enr.viaCDN[0] {
		t.Fatalf("WebSocket 接入应标成可能经代理：%v", enr.viaCDN)
	}
}

// HTTPS 接入：POST 一帧，回一帧；被拒时 403 + 状态帧 EnrollDenied。
func TestHTTPEnroll(t *testing.T) {
	enr := &fakeEnroller{}
	env := startServer(t, enr, &fakeAuth{})
	var body bytes.Buffer
	if err := framing.WriteMessage(&body, &nodev1.EnrollRequest{Token: "tok", RequestId: "r"}); err != nil {
		t.Fatal(err)
	}
	resp, err := env.httpClient(nil).Post(env.url(PathEnroll), contentFrames, &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	var res nodev1.EnrollResponse
	if err := framing.Read(resp.Body, &res); err != nil || res.GetServerId() != testServerID.String() {
		t.Fatalf("接入响应：%v %v", &res, err)
	}
	enr.mu.Lock()
	if len(enr.viaCDN) != 1 || enr.viaCDN[0] {
		t.Fatalf("HTTPS 接入是直连，照常回填：%v", enr.viaCDN)
	}
	enr.mu.Unlock()

	denied := startServer(t, &fakeEnroller{err: service.ErrEnrollDenied}, &fakeAuth{})
	body.Reset()
	_ = framing.WriteMessage(&body, &nodev1.EnrollRequest{Token: "bad"})
	resp2, err := denied.httpClient(nil).Post(denied.url(PathEnroll), contentFrames, &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var m nodev1.EnrollResponse
	rerr := framing.Read(resp2.Body, &m)
	var st *framing.Status
	if resp2.StatusCode != http.StatusForbidden || !errors.As(rerr, &st) || st.Code != framing.CodeEnrollDenied {
		t.Fatalf("被拒应 403 + EnrollDenied：%d %v", resp2.StatusCode, rerr)
	}
}

// pollCall 发一次长轮询请求，返回状态码、会话头与响应体。
func pollCall(t *testing.T, cli *http.Client, url, session string, body []byte) (int, string, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentFrames)
	if session != "" {
		req.Header.Set(HeaderSession, session)
	}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("%s：%v", url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get(HeaderSession), data
}

func frames(t *testing.T, data []byte) ([]*nodev1.SessionResponse, *framing.Status) {
	t.Helper()
	r := bytes.NewReader(data)
	var out []*nodev1.SessionResponse
	for {
		var m nodev1.SessionResponse
		err := framing.Read(r, &m)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		var st *framing.Status
		if errors.As(err, &st) {
			return out, st
		}
		if err != nil {
			t.Fatalf("解帧：%v", err)
		}
		out = append(out, &m)
	}
}

// HTTPS 长轮询：open 建会话，recv 取到 Welcome，send 流量后 recv 取到 ack，close 结束。
func TestPollSessionRoundTrip(t *testing.T) {
	env := startServer(t, &fakeEnroller{}, &fakeAuth{})
	cert := env.ca.ClientCert(t, testServerID)
	cli := env.httpClient(&cert)

	var body bytes.Buffer
	h := helloReq(1)
	h.GetHello().Transport = nodev1.Transport_TRANSPORT_HTTPS
	_ = framing.WriteMessage(&body, h)
	code, sid, _ := pollCall(t, cli, env.url(PathPollOpen), "", body.Bytes())
	if code != http.StatusOK || sid == "" {
		t.Fatalf("open：%d %q", code, sid)
	}
	code, _, data := pollCall(t, cli, env.url(PathPollRecv), sid, nil)
	msgs, st := frames(t, data)
	if code != http.StatusOK || st != nil || len(msgs) == 0 || msgs[0].GetWelcome() == nil {
		t.Fatalf("recv 应先得到 Welcome：%d %v %v", code, st, msgs)
	}
	body.Reset()
	_ = framing.WriteMessage(&body, trafficReq(2, "p-1"))
	if code, _, _ = pollCall(t, cli, env.url(PathPollSend), sid, body.Bytes()); code != http.StatusOK {
		t.Fatalf("send：%d", code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for acked := false; !acked; {
		if time.Now().After(deadline) {
			t.Fatal("没等到 TrafficAck")
		}
		_, _, data = pollCall(t, cli, env.url(PathPollRecv), sid, nil)
		msgs, st = frames(t, data)
		if st != nil {
			t.Fatalf("会话提前结束：%v", st)
		}
		for _, m := range msgs {
			acked = acked || m.GetTrafficAck().GetReportId() == "p-1"
		}
	}
	if h, ok := env.back.lastHello(); !ok || h.Transport != service.TransportHTTPS {
		t.Fatalf("Hello 的通道应记为 https：%+v", h)
	}
	if code, _, _ = pollCall(t, cli, env.url(PathPollClose), sid, nil); code != http.StatusOK {
		t.Fatalf("close：%d", code)
	}
	if code, _, _ = pollCall(t, cli, env.url(PathPollRecv), sid, nil); code != http.StatusNotFound {
		t.Fatalf("关了之后 recv 应 404：%d", code)
	}
}

// 别的服务器拿着会话 id 来取：证书里的 server_id 对不上，404。没有客户端证书：401。
func TestPollSessionIsBoundToCert(t *testing.T) {
	env := startServer(t, &fakeEnroller{}, &fakeAuth{})
	cert := env.ca.ClientCert(t, testServerID)
	var body bytes.Buffer
	_ = framing.WriteMessage(&body, helloReq(1))
	_, sid, _ := pollCall(t, env.httpClient(&cert), env.url(PathPollOpen), "", body.Bytes())
	other := env.ca.ClientCert(t, uuid.MustParse("0190a000-0000-7000-8000-000000000002"))
	if code, _, _ := pollCall(t, env.httpClient(&other), env.url(PathPollRecv), sid, nil); code != http.StatusNotFound {
		t.Fatalf("别人的会话应 404：%d", code)
	}
	if code, _, _ := pollCall(t, env.httpClient(nil), env.url(PathPollRecv), sid, nil); code != http.StatusUnauthorized {
		t.Fatalf("没证书应 401：%d", code)
	}
}

// 同一台服务器下的另一台机器（server_id 相同、实例号不同）拿着会话 id 来取、来发、来关：都 404，原来那台照常。
func TestPollSessionIsBoundToInstance(t *testing.T) {
	auth := &fakeAuth{instances: map[string]uuid.UUID{}}
	env := startServer(t, &fakeEnroller{}, auth)
	first := env.ca.ClientCert(t, testServerID)
	second := env.ca.ClientCert(t, testServerID)
	auth.mu.Lock()
	auth.instances[second.Leaf.SerialNumber.String()] = uuid.MustParse("0190a000-0000-7000-8000-0000000000b2")
	auth.mu.Unlock()

	var body bytes.Buffer
	_ = framing.WriteMessage(&body, helloReq(1))
	_, sid, _ := pollCall(t, env.httpClient(&first), env.url(PathPollOpen), "", body.Bytes())
	for _, path := range []string{PathPollRecv, PathPollSend, PathPollClose} {
		if code, _, _ := pollCall(t, env.httpClient(&second), env.url(path), sid, nil); code != http.StatusNotFound {
			t.Fatalf("另一台机器对 %s 应 404：%d", path, code)
		}
	}
	code, _, data := pollCall(t, env.httpClient(&first), env.url(PathPollRecv), sid, nil)
	if msgs, st := frames(t, data); code != http.StatusOK || st != nil || len(msgs) == 0 || msgs[0].GetWelcome() == nil {
		t.Fatalf("建会话的那台应照常取到 Welcome：%d %v %v", code, st, msgs)
	}
}

// 节点很久不来轮询：清理把会话关掉，会话层登记随之移出。
func TestPollSessionIdleSweep(t *testing.T) {
	env := startServer(t, &fakeEnroller{}, &fakeAuth{})
	cert := env.ca.ClientCert(t, testServerID)
	var body bytes.Buffer
	_ = framing.WriteMessage(&body, helloReq(1))
	_, sid, _ := pollCall(t, env.httpClient(&cert), env.url(PathPollOpen), "", body.Bytes())
	waitFor(t, 2*time.Second, func() bool { return env.sess.Len() == 1 }, "会话登记")
	if env.srv.polls.get(sid) == nil {
		t.Fatal("会话不在登记表里")
	}
	env.srv.polls.sweep(time.Now().Add(pollIdle + time.Second))
	waitFor(t, 3*time.Second, func() bool { return env.sess.Len() == 0 }, "闲置会话被清理")
}

func waitFor(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

package hysteria2

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/quic-go/qpack"
	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
	"github.com/sagernet/quic-go/quicvarint"
	"github.com/sagernet/sing/common/auth"
	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

type masqueSeen struct {
	user string
	dest M.Socksaddr
}

// masqueEchoHandler 把 CONNECT-UDP 会话收到的包原样发回，并记下用户与目标。
type masqueEchoHandler struct {
	nopHandler
	seen chan masqueSeen
	// noHeadroom 让回包缓冲不留头部余量，走 WritePacket 另分配的路径。
	noHeadroom bool
}

func (h *masqueEchoHandler) NewPacketConnectionEx(ctx context.Context, conn N.PacketConn, _ M.Socksaddr, dest M.Socksaddr, _ N.CloseHandlerFunc) {
	user, _ := auth.UserFromContext[string](ctx)
	h.seen <- masqueSeen{user: user, dest: dest}
	defer conn.Close()
	for {
		b := buf.NewPacket()
		if !h.noHeadroom {
			b.Resize(8, 0) // 留头部余量，走就地写 Context ID 的路径
		}
		if _, err := conn.ReadPacket(b); err != nil {
			b.Release()
			return
		}
		if err := conn.WritePacket(b, dest); err != nil {
			return
		}
	}
}

func dialMASQUE(t testing.TB, addr string) *http3.ClientConn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := quic.DialAddr(ctx, addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{http3.NextProtoH3}}, &quic.Config{EnableDatagrams: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseWithError(0, "") })
	cc := (&http3.Transport{EnableDatagrams: true}).NewClientConn(conn)
	select {
	case <-cc.ReceivedSettings():
	case <-ctx.Done():
		t.Fatal("没收到服务端 SETTINGS")
	}
	if !cc.Settings().EnableDatagrams || !cc.Settings().EnableExtendedConnect {
		t.Fatalf("服务端 SETTINGS 没声明 H3_DATAGRAM / 扩展 CONNECT：%+v", cc.Settings())
	}
	return cc
}

func openConnectUDP(t testing.TB, cc *http3.ClientConn, target, authz string) (*http3.RequestStream, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rs, err := cc.OpenRequestStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://hy2.test"+hy3wire.MasquePathPrefix+target+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Proto = hy3wire.ConnectUDPProtocol
	req.Header.Set("Capsule-Protocol", "?1")
	if authz != "" {
		req.Header.Set("Proxy-Authorization", authz)
	}
	if err := rs.SendRequestHeader(req); err != nil {
		t.Fatal(err)
	}
	resp, err := rs.ReadResponse()
	if err != nil {
		t.Fatal(err)
	}
	return rs, resp.StatusCode
}

func hy2Auth(t *testing.T, cc *http3.ClientConn) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://hysteria/auth", nil)
	req.Header.Set("Hysteria-Auth", testAuthPassword)
	req.Header.Set("Hysteria-CC-RX", "0")
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestMASQUEConnectUDPEcho(t *testing.T) {
	for _, authz := range []string{
		"Bearer " + testAuthPassword,
		"Basic " + base64.StdEncoding.EncodeToString([]byte("any:"+testAuthPassword)),
	} {
		h := &masqueEchoHandler{seen: make(chan masqueSeen, 1)}
		addr := startPreAuthTestService(t, preAuthTestOptions{handler: h, masqueMode: MASQUEAuto})
		cc := dialMASQUE(t, addr)
		rs, status := openConnectUDP(t, cc, "dns.test/5353", authz)
		if status != http.StatusOK {
			t.Fatalf("%s：CONNECT-UDP 得到 %d", authz, status)
		}
		payload := []byte("masque-udp-payload")
		if err := rs.SendDatagram(append([]byte{0}, payload...)); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-h.seen:
			if got.user != "user" || got.dest.String() != "dns.test:5353" {
				t.Fatalf("会话用户 / 目标不对：%+v", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("服务端没建 UDP 会话")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		echo, err := rs.ReceiveDatagram(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(echo, append([]byte{0}, payload...)) {
			t.Fatalf("回包 %q", echo)
		}
	}
}

// 认证不过、模式没开、hy2 已认证的连接，CONNECT-UDP 都交伪装站（缺省 404）。
func TestMASQUERejectsToMasquerade(t *testing.T) {
	h := &masqueEchoHandler{seen: make(chan masqueSeen, 1)}
	auto := startPreAuthTestService(t, preAuthTestOptions{handler: h, masqueMode: MASQUEAuto})
	if _, status := openConnectUDP(t, dialMASQUE(t, auto), "1.1.1.1/53", "Bearer wrong"); status != http.StatusNotFound {
		t.Fatalf("口令错误得到 %d", status)
	}
	if _, status := openConnectUDP(t, dialMASQUE(t, auto), "1.1.1.1/53", ""); status != http.StatusNotFound {
		t.Fatalf("没带凭据得到 %d", status)
	}
	cc := dialMASQUE(t, auto)
	if status := hy2Auth(t, cc); status != 233 {
		t.Fatalf("hy2 认证得到 %d", status)
	}
	if _, status := openConnectUDP(t, cc, "1.1.1.1/53", "Bearer "+testAuthPassword); status != http.StatusNotFound {
		t.Fatalf("hy2 已认证的连接上 CONNECT-UDP 得到 %d", status)
	}

	off := startPreAuthTestService(t, preAuthTestOptions{handler: h})
	conn := dialPreAuth(t, off)
	t.Cleanup(func() { _ = conn.CloseWithError(0, "") })
	offCC := (&http3.Transport{EnableDatagrams: true}).NewClientConn(conn)
	<-offCC.ReceivedSettings()
	if offCC.Settings().EnableDatagrams {
		t.Fatal("没开 masque 时不应声明 H3_DATAGRAM（与原 hy2 一致）")
	}
	if _, status := openConnectUDP(t, offCC, "1.1.1.1/53", "Bearer "+testAuthPassword); status != http.StatusNotFound {
		t.Fatalf("没开 masque 时 CONNECT-UDP 得到 %d", status)
	}
	select {
	case got := <-h.seen:
		t.Fatalf("被拒的请求不应建会话：%+v", got)
	default:
	}
}

// masque 专用节点不接 hy2 认证；masque 认证过的连接再发 hy2 /auth 不起第二个收包协程。
func TestMASQUEOnlyRejectsHY2Auth(t *testing.T) {
	h := &masqueEchoHandler{seen: make(chan masqueSeen, 1)}
	only := startPreAuthTestService(t, preAuthTestOptions{handler: h, masqueMode: MASQUEOnly})
	if status := hy2Auth(t, dialMASQUE(t, only)); status != http.StatusNotFound {
		t.Fatalf("masque 专用节点上 hy2 认证得到 %d", status)
	}

	auto := startPreAuthTestService(t, preAuthTestOptions{handler: h, masqueMode: MASQUEAuto})
	cc := dialMASQUE(t, auto)
	rs, status := openConnectUDP(t, cc, "dns.test/5353", "Bearer "+testAuthPassword)
	if status != http.StatusOK {
		t.Fatalf("CONNECT-UDP 得到 %d", status)
	}
	if status := hy2Auth(t, cc); status != 233 {
		t.Fatalf("masque 连接上的 hy2 认证得到 %d", status)
	}
	// 数据报仍归 http3 分发到这条请求流；hy2 的 loopMessages 若被起了会把它抢走。
	if err := rs.SendDatagram([]byte{0, 'x'}); err != nil {
		t.Fatal(err)
	}
	<-h.seen
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if echo, err := rs.ReceiveDatagram(ctx); err != nil || !bytes.Equal(echo, []byte{0, 'x'}) {
		t.Fatalf("回包 %q err=%v", echo, err)
	}
}

// BenchmarkMASQUEEcho 量一个 UDP 包经 CONNECT-UDP 往返的整进程分配（含客户端与
// quic-go；http3 发数据报自己会复制一份，那一次不是本实现的）。
func BenchmarkMASQUEEcho(b *testing.B) {
	b.Run("headroom", func(b *testing.B) { benchMASQUEEcho(b, false) })
	b.Run("no-headroom", func(b *testing.B) { benchMASQUEEcho(b, true) })
}

func benchMASQUEEcho(b *testing.B, noHeadroom bool) {
	h := &masqueEchoHandler{seen: make(chan masqueSeen, 1), noHeadroom: noHeadroom}
	addr := startPreAuthTestService(b, preAuthTestOptions{handler: h, masqueMode: MASQUEAuto})
	rs, status := openConnectUDP(b, dialMASQUE(b, addr), "dns.test/5353", "Bearer "+testAuthPassword)
	if status != http.StatusOK {
		b.Fatalf("CONNECT-UDP 得到 %d", status)
	}
	packet := append([]byte{0}, bytes.Repeat([]byte("p"), 1000)...)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := rs.SendDatagram(packet); err != nil {
			b.Fatal(err)
		}
		if _, err := rs.ReceiveDatagram(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMASQUECredential(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte("u:p:w"))
	for header, want := range map[string]string{
		"Bearer tok":     "tok",
		"bearer  tok ":   "tok",
		"Basic " + basic: "p:w",
		"Basic !!":       "",
		"Basic " + base64.StdEncoding.EncodeToString([]byte("nocolon")): "",
		"Digest x": "",
		"tok":      "",
		"":         "",
	} {
		if got := masqueCredential(header); got != want {
			t.Fatalf("%q：得到 %q，想要 %q", header, got, want)
		}
	}
}

// masqueEndHandler 记下会话建立与结束（ReadPacket 出错即会话已收尾）。
type masqueEndHandler struct {
	nopHandler
	seen, done chan struct{}
}

func (h *masqueEndHandler) NewPacketConnectionEx(_ context.Context, conn N.PacketConn, _ M.Socksaddr, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	defer close(h.done)
	defer conn.Close()
	close(h.seen)
	for {
		b := buf.NewPacket()
		_, err := conn.ReadPacket(b)
		b.Release()
		if err != nil {
			return
		}
	}
}

// CONNECT-UDP 流上 DATA 之后的 HEADERS 会被 http3 当 trailer 解码，只按压缩长度
// （缺省 1MB）设限，解出来随会话一直占着：1MB 的静态表引用每条流约 17MB
// （GHSA-vvgj-x9jq-8cj9，sagernet/quic-go 的 v0.59 线没有修复）。CONNECT 之后
// 只许 DATA（RFC 9114 4.4），读到 trailer 就收尾会话，并以 H3_FRAME_UNEXPECTED
// 关掉整条连接。客户端手写帧才发得出。
func TestMASQUETrailerEndsSession(t *testing.T) {
	h := &masqueEndHandler{seen: make(chan struct{}), done: make(chan struct{})}
	addr := startPreAuthTestService(t, preAuthTestOptions{handler: h, masqueMode: MASQUEAuto})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := quic.DialAddr(ctx, addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{http3.NextProtoH3}}, &quic.Config{EnableDatagrams: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseWithError(0, "")
	frame := func(typ uint64, payload []byte) []byte {
		b := quicvarint.Append(nil, typ)
		b = quicvarint.Append(b, uint64(len(payload)))
		return append(b, payload...)
	}
	// 客户端 SETTINGS 声明 H3_DATAGRAM（0x33），服务端才接 CONNECT-UDP。
	ctrl, err := conn.OpenUniStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Write(append([]byte{0x00}, frame(0x04, []byte{0x33, 0x01})...)); err != nil {
		t.Fatal(err)
	}
	var block bytes.Buffer
	enc := qpack.NewEncoder(&block)
	for _, f := range []qpack.HeaderField{
		{Name: ":method", Value: http.MethodConnect}, {Name: ":protocol", Value: hy3wire.ConnectUDPProtocol},
		{Name: ":scheme", Value: "https"}, {Name: ":authority", Value: "hy2.test"},
		{Name: ":path", Value: hy3wire.MasquePathPrefix + "dns.test/5353/"},
		{Name: "capsule-protocol", Value: "?1"}, {Name: "proxy-authorization", Value: "Bearer " + testAuthPassword},
	} {
		_ = enc.WriteField(f)
	}
	str, err := conn.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := str.Write(frame(0x01, block.Bytes())); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.seen:
	case <-ctx.Done():
		t.Fatal("CONNECT-UDP 会话没建起来")
	}
	// 4096 个 1 字节的静态表引用（62 号，解出约 100 字节一个），不发 FIN。
	trailer := append([]byte{0, 0}, bytes.Repeat([]byte{0xc0 | 62}, 4096)...)
	if _, err := str.Write(frame(0x01, trailer)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.done:
	case <-ctx.Done():
		t.Fatal("读到 trailer 后会话没收尾")
	}
	select {
	case <-conn.Context().Done():
	case <-ctx.Done():
		t.Fatal("读到 trailer 后连接没关")
	}
	var appErr *quic.ApplicationError
	if cause := context.Cause(conn.Context()); !errors.As(cause, &appErr) || !appErr.Remote || appErr.ErrorCode != quic.ApplicationErrorCode(http3.ErrCodeFrameUnexpected) {
		t.Fatalf("连接要由服务端以 H3_FRAME_UNEXPECTED 关闭，实际 %v", cause)
	}
}

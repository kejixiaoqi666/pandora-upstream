package kernel

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// withSniffTimeout 在这个用例里把嗅探等待改成 d，结束时恢复默认。
func withSniffTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	SetSniffTimeout(d)
	t.Cleanup(func() { SetSniffTimeout(DefaultSniffTimeout) })
}

// sniffClientHello 用标准库 TLS 客户端生成一份真实的 ClientHello（记录层原样）。
func sniffClientHello(t *testing.T, serverName string) []byte {
	t.Helper()
	c, s := net.Pipe()
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 64<<10)
		n, _ := s.Read(buf)
		_ = s.Close()
		got <- buf[:n]
	}()
	_ = tls.Client(c, &tls.Config{ServerName: serverName, InsecureSkipVerify: true}).Handshake()
	_ = c.Close()
	return <-got
}

// sniffUpstreamServer 是嗅探之后拨到的「目标」：一个回环 TCP 监听。dial 记下每次拨号的 meta 与 ctx。
type sniffUpstreamServer struct {
	ln    net.Listener
	metas chan route.Meta
	ctxs  chan context.Context
}

func newSniffUpstreamServer(t *testing.T) *sniffUpstreamServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return &sniffUpstreamServer{ln: ln, metas: make(chan route.Meta, 4), ctxs: make(chan context.Context, 4)}
}

func (s *sniffUpstreamServer) dial(ctx context.Context, meta route.Meta) (net.Conn, error) {
	s.metas <- meta
	s.ctxs <- ctx
	var d net.Dialer
	return d.DialContext(ctx, "tcp", s.ln.Addr().String())
}

func (s *sniffUpstreamServer) accept(t *testing.T) net.Conn {
	t.Helper()
	_ = s.ln.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
	c, err := s.ln.Accept()
	if err != nil {
		t.Fatalf("上游没被拨到：%v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func (s *sniffUpstreamServer) meta(t *testing.T, within time.Duration) route.Meta {
	t.Helper()
	select {
	case m := <-s.metas:
		return m
	case <-time.After(within):
		t.Fatalf("%v 内没有拨号", within)
		return route.Meta{}
	}
}

func (s *sniffUpstreamServer) noDial(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case m := <-s.metas:
		t.Fatalf("不该拨号，却按 %+v 拨了", m)
	case <-time.After(wait):
	}
}

func readFull(t *testing.T, c net.Conn, n int) []byte {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	b := make([]byte, n)
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatalf("读 %d 字节：%v", n, err)
	}
	return b
}

var sniffTestDest = M.SocksaddrFrom(netip.MustParseAddr("203.0.113.9"), 443)

func sniffTestMeta() route.Meta {
	return route.Meta{IP: sniffTestDest.Addr, Port: 443, Network: "tcp", Protocol: "vless", UserID: 7}
}

func TestSniffConnTLSPicksSNIAndForwardsBytes(t *testing.T) {
	withSniffTimeout(t, 5*time.Second) // 远大于用例时长：拨号只能由收全 ClientHello 触发
	srv := newSniffUpstreamServer(t)
	hello := sniffClientHello(t, "Video.Example.com")
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, srv.dial)
	defer c.Close()

	if n, err := c.Write(hello[:10]); err != nil || n != 10 {
		t.Fatalf("写前 10 字节：n=%d err=%v", n, err)
	}
	srv.noDial(t, 50*time.Millisecond)
	if _, err := c.Write(hello[10:]); err != nil {
		t.Fatalf("写完 ClientHello：%v", err)
	}
	m := srv.meta(t, time.Second)
	want := sniffTestMeta()
	want.AppProtocol, want.Domain = "tls", "video.example.com"
	if !reflect.DeepEqual(m, want) { // Meta 带函数字段（ResolveIP），不能直接比
		t.Fatalf("拨号 meta：%+v，要 %+v", m, want)
	}
	up := srv.accept(t)
	if got := readFull(t, up, len(hello)); !bytes.Equal(got, hello) {
		t.Fatal("上游收到的字节与客户端写的不一样")
	}
	// 之后的读写直接走上游。
	if _, err := up.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	if got := readFull(t, c, 4); string(got) != "pong" {
		t.Fatalf("读回 %q", got)
	}
	if _, err := c.Write([]byte("more")); err != nil {
		t.Fatal(err)
	}
	if got := readFull(t, up, 4); string(got) != "more" {
		t.Fatalf("上游读到 %q", got)
	}
	if c.DirectWrite() == nil || c.RemoteAddr().String() != up.LocalAddr().String() {
		t.Fatal("上游建好后应交出底层连接")
	}
}

func TestSniffConnKeepsClientDomain(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	meta := sniffTestMeta()
	meta.Domain = "client.example.com"
	c := newSniffConn(context.Background(), meta, sniffTestDest, srv.dial)
	defer c.Close()
	if _, err := c.Write(sniffClientHello(t, "sni.example.net")); err != nil {
		t.Fatal(err)
	}
	if m := srv.meta(t, time.Second); m.Domain != "client.example.com" || m.AppProtocol != "tls" {
		t.Fatalf("客户端给的域名被嗅到的覆盖了：%+v", m)
	}
}

// 服务端先说话（SSH、SMTP）：客户端一直不写，等满嗅探超时按原信息拨号，读得到服务端的问候。
func TestSniffConnServerFirstDialsAfterTimeout(t *testing.T) {
	withSniffTimeout(t, 80*time.Millisecond)
	srv := newSniffUpstreamServer(t)
	start := time.Now()
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, srv.dial)
	defer c.Close()
	got := make(chan string, 1)
	go func() {
		b := make([]byte, 64)
		n, err := c.Read(b)
		got <- string(b[:n]) + errString(err)
	}()
	m := srv.meta(t, 2*time.Second)
	if waited := time.Since(start); waited < 80*time.Millisecond {
		t.Fatalf("没等满嗅探超时就拨了：%v", waited)
	}
	if !reflect.DeepEqual(m, sniffTestMeta()) {
		t.Fatalf("没有数据时 meta 不该变：%+v", m)
	}
	up := srv.accept(t)
	_, _ = up.Write([]byte("SSH-2.0-OpenSSH\r\n"))
	select {
	case s := <-got:
		if s != "SSH-2.0-OpenSSH\r\n" {
			t.Fatalf("读到 %q", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("读不到服务端的问候")
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return " err=" + err.Error()
}

// 数据没收全就超时：认出多少算多少，攒的字节原样交给上游，后面的照常转发。
func TestSniffConnPartialThenTimeout(t *testing.T) {
	withSniffTimeout(t, 50*time.Millisecond)
	srv := newSniffUpstreamServer(t)
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, srv.dial)
	defer c.Close()
	if _, err := c.Write([]byte("GET / HT")); err != nil {
		t.Fatal(err)
	}
	if m := srv.meta(t, 2*time.Second); m.AppProtocol != "http" || m.Domain != "" {
		t.Fatalf("meta：%+v", m)
	}
	up := srv.accept(t)
	if _, err := c.Write([]byte("TP/1.1\r\n")); err != nil {
		t.Fatal(err)
	}
	if got := readFull(t, up, 16); string(got) != "GET / HTTP/1.1\r\n" {
		t.Fatalf("上游读到 %q", got)
	}
}

// 攒满 MaxBytes 还认不全：不再等超时，按已认出的拨号，一字节不丢。
func TestSniffConnMaxBytesDialsWithoutTimeout(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, srv.dial)
	defer c.Close()
	payload := []byte("GET /" + strings.Repeat("a", 20<<10))
	done := make(chan error, 1)
	go func() { _, err := c.Write(payload); done <- err }()
	if m := srv.meta(t, time.Second); m.AppProtocol != "http" {
		t.Fatalf("meta：%+v", m)
	}
	up := srv.accept(t)
	if got := readFull(t, up, len(payload)); !bytes.Equal(got, payload) {
		t.Fatal("上游收到的字节不对")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSniffConnDialFailure(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	boom := errors.New("拨号失败")
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, func(context.Context, route.Meta) (net.Conn, error) { return nil, boom })
	defer c.Close()
	_, err := c.Write(sniffClientHello(t, "a.example.com"))
	if !errors.Is(err, boom) || base.ClassifyConnError(err) != base.ConnErrUpstream {
		t.Fatalf("Write：%v（分类 %s）", err, base.ClassifyConnError(err))
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, boom) {
		t.Fatalf("Read：%v", err)
	}
	if _, err := c.Write([]byte("x")); !errors.Is(err, boom) {
		t.Fatalf("再写：%v", err)
	}
}

// 还在攒数据时关闭：等着的读立即返回，之后不再拨号。
func TestSniffConnCloseWhilePending(t *testing.T) {
	withSniffTimeout(t, 50*time.Millisecond)
	srv := newSniffUpstreamServer(t)
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, srv.dial)
	_, _ = c.Write([]byte("GET"))
	got := make(chan error, 1)
	go func() { _, err := c.Read(make([]byte, 1)); got <- err }()
	time.Sleep(10 * time.Millisecond)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Read：%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close 没有打断等结果的读")
	}
	srv.noDial(t, 150*time.Millisecond)
}

// 正在拨号时关闭：拨号的 ctx 被取消、拨号中止，Close 不等拨号。
func TestSniffConnCloseWhileDialing(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	hello := sniffClientHello(t, "a.example.com")
	dialing := make(chan struct{})
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, func(ctx context.Context, _ route.Meta) (net.Conn, error) {
		close(dialing)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	wrote := make(chan error, 1)
	go func() { _, err := c.Write(hello); wrote <- err }()
	<-dialing
	start := time.Now()
	_ = c.Close()
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("Close 等了拨号 %v", d)
	}
	select {
	case err := <-wrote:
		if err == nil {
			t.Fatal("拨号被取消，Write 应报错")
		}
	case <-time.After(time.Second):
		t.Fatal("Close 没有中止拨号")
	}
}

// 入站的 ctx 在 DialTCP 返回后就结束（如 fraw）：嗅探之后的拨号不能跟着被取消，但有自己的时限。
func TestSniffConnDialContextDetachedFromInbound(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	inbound, cancel := context.WithCancel(context.Background())
	c := newSniffConn(inbound, sniffTestMeta(), sniffTestDest, srv.dial)
	defer c.Close()
	cancel()
	if _, err := c.Write(sniffClientHello(t, "a.example.com")); err != nil {
		t.Fatalf("入站 ctx 取消后拨号失败：%v", err)
	}
	ctx := <-srv.ctxs
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > sniffDialTimeout {
		t.Fatalf("拨号 ctx 没有时限：%v %v", deadline, ok)
	}
	srv.accept(t)
}

// 上游定下来之前设的读截止时间：叫醒等着的读，读返回超时；建好之后补到上游。
func TestSniffConnDeadlinesBeforeUpstream(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, srv.dial)
	defer c.Close()
	got := make(chan error, 1)
	go func() { _, err := c.Read(make([]byte, 1)); got <- err }()
	time.Sleep(20 * time.Millisecond)
	_ = c.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	select {
	case err := <-got:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("Read：%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("读截止时间没有打断等结果的读")
	}

	_ = c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if _, err := c.Write(sniffClientHello(t, "a.example.com")); err != nil {
		t.Fatal(err)
	}
	srv.accept(t) // 上游不回数据
	start := time.Now()
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("上游的读截止时间没补上：%v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("超时来得太晚：%v", d)
	}
}

// 客户端半关闭：没认全也立即拨号，攒的字节送到，半关闭传给上游。
func TestSniffConnCloseWriteDialsAndHalfCloses(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, srv.dial)
	defer c.Close()
	_, _ = c.Write([]byte("GET / HTTP/1.1\r\n"))
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if m := srv.meta(t, time.Second); m.AppProtocol != "http" {
		t.Fatalf("meta：%+v", m)
	}
	up := srv.accept(t)
	_ = up.SetReadDeadline(time.Now().Add(3 * time.Second))
	all, err := io.ReadAll(up)
	if err != nil || string(all) != "GET / HTTP/1.1\r\n" {
		t.Fatalf("上游读到 %q err=%v（应读完后见 EOF）", all, err)
	}
}

// 计时器与写入同时下结论：字节一个不丢、顺序不乱（配合 -race 跑）。
func TestSniffConnTimerRacesWrites(t *testing.T) {
	withSniffTimeout(t, time.Millisecond)
	hello := sniffClientHello(t, "race.example.com")
	for range 30 {
		srv := newSniffUpstreamServer(t)
		c := newSniffConn(context.Background(), sniffTestMeta(), sniffTestDest, srv.dial)
		go func() {
			for i := range hello {
				if _, err := c.Write(hello[i : i+1]); err != nil {
					return
				}
			}
		}()
		srv.meta(t, time.Second)
		up := srv.accept(t)
		if got := readFull(t, up, len(hello)); !bytes.Equal(got, hello) {
			t.Fatal("字节乱序或丢失")
		}
		_ = c.Close()
	}
}

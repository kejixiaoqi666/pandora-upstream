package hysteria2

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/internal/nativewire/hysteria2/internal/protocol"
	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// 认证前按「空闲」关连接（Pandora 改动，round-r5）：像真站一样，伪装站正常在服务、
// 有请求在途的连接不关；没有在途请求持续到空闲时限才关。

// slowMasquerade 在 /slow 上慢慢应答，其余立即 204。
var slowMasquerade = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/slow":
		time.Sleep(3 * time.Second)
	case "/body":
		// 请求体要读得到：读请求头的限时不能管到请求体。
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != "late body" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
})

func masqueradeGet(t *testing.T, cc *http3.ClientConn, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://hy2.test"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatalf("伪装站请求 %s 失败：%v", path, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("伪装站请求 %s 得到 %d", path, resp.StatusCode)
	}
}

func dialMasqueradeClient(t *testing.T, addr string) (*quic.Conn, *http3.ClientConn) {
	t.Helper()
	conn := dialPreAuth(t, addr)
	t.Cleanup(func() { _ = conn.CloseWithError(0, "") })
	return conn, (&http3.Transport{}).NewClientConn(conn)
}

// 没有在途请求的未认证连接空闲到点被关：握手后什么也不发的，与请求做完后不再发的各一条。
func TestPreAuthIdleConnClosed(t *testing.T) {
	const idleTimeout = 1 * time.Second
	addr := startPreAuthTestService(t, preAuthTestOptions{idleTimeout: idleTimeout, masquerade: slowMasquerade})
	type watched struct {
		name   string
		conn   *quic.Conn
		idleAt time.Time
		closed chan time.Time
	}
	watch := func(name string, conn *quic.Conn, idleAt time.Time) watched {
		w := watched{name: name, conn: conn, idleAt: idleAt, closed: make(chan time.Time, 1)}
		context.AfterFunc(conn.Context(), func() { w.closed <- time.Now() })
		return w
	}
	silent := dialPreAuth(t, addr)
	defer silent.CloseWithError(0, "")
	ws := []watched{watch("握手后不发", silent, time.Now())}
	conn, cc := dialMasqueradeClient(t, addr)
	masqueradeGet(t, cc, "/")
	ws = append(ws, watch("请求做完后不发", conn, time.Now()))
	for _, w := range ws {
		select {
		case at := <-w.closed:
			if idle := at.Sub(w.idleAt); idle < idleTimeout-300*time.Millisecond {
				t.Fatalf("%s：空闲时限 %v，连接空闲 %v 就被关", w.name, idleTimeout, idle)
			}
		case <-time.After(idleTimeout + 3*time.Second):
			t.Fatalf("%s：空闲时限 %v，连接到点仍未被关", w.name, idleTimeout)
		}
	}
}

// 读请求头的限时只管请求头：请求头读完之后，晚于限时才到的请求体照常读得到。
func TestPreAuthHeaderTimeoutSparesRequestBody(t *testing.T) {
	const headerTimeout = 1 * time.Second
	addr := startPreAuthTestService(t, preAuthTestOptions{headerTimeout: headerTimeout, masquerade: slowMasquerade})
	_, cc := dialMasqueradeClient(t, addr)
	pr, pw := io.Pipe()
	go func() {
		time.Sleep(headerTimeout + 500*time.Millisecond)
		_, _ = pw.Write([]byte("late body"))
		_ = pw.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://hy2.test/body", pr)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("请求头读完后晚到的请求体读不到：得到 %d", resp.StatusCode)
	}
}

// echoHandler 把 TCP 请求的数据原样写回。
type echoHandler struct{ nopHandler }

func (echoHandler) NewConnectionEx(_ context.Context, conn net.Conn, _ M.Socksaddr, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	defer conn.Close()
	_, _ = io.Copy(conn, conn)
}

// 收流时还没认证、认证之后才发完的 TCP 请求流不受读请求头限时约束：限时过后照常转发。
func TestPreAuthStreamUsedForTCPAfterAuth(t *testing.T) {
	const headerTimeout = 1 * time.Second
	addr := startPreAuthTestService(t, preAuthTestOptions{headerTimeout: headerTimeout, handler: echoHandler{}})
	conn, cc := dialMasqueradeClient(t, addr)
	request := protocol.WriteTCPRequest("127.0.0.1:80", nil)
	defer request.Release()
	head := request.Bytes()
	str, err := conn.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	// 只发帧类型的第一个字节：服务端在认证前收下这条流，Peek 帧类型等着。
	if _, err := str.Write(head[:1]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	req, _ := http.NewRequest(http.MethodPost, "https://"+protocol.URLHost+protocol.URLPath, nil)
	protocol.AuthRequestToHeader(req.Header, protocol.AuthRequest{Auth: testAuthPassword})
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != protocol.StatusAuthOK {
		t.Fatalf("认证得到 %d", resp.StatusCode)
	}
	if _, err := str.Write(head[1:]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(headerTimeout + 500*time.Millisecond)
	if _, err := str.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	_ = str.SetReadDeadline(time.Now().Add(5 * time.Second))
	ok, msg, err := protocol.ReadTCPResponse(str)
	if err != nil || !ok {
		t.Fatalf("TCP 应答：ok=%v msg=%q err=%v", ok, msg, err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(str, got); err != nil || !bytes.Equal(got, []byte("ping")) {
		t.Fatalf("读请求头限时之后 TCP 转发断了：%q %v", got, err)
	}
}

// 伪装站正常在服务的未认证连接不关：先有一条在途时间比空闲时限长的请求，之后接连不断地请求，
// 总时长是空闲时限的 7 倍，连接一直开着。守的是「按空闲关、不按存活时长关，在途请求算不空闲」。
// 时限调成 300ms，旧版 2 秒时限持续 11 秒的场景按比例缩短。
func TestPreAuthActiveMasqueradeConnSurvives(t *testing.T) {
	const idleTimeout = 300 * time.Millisecond
	entered := make(chan struct{})
	release := make(chan struct{})
	masquerade := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			close(entered)
			<-release
		}
		w.WriteHeader(http.StatusNoContent)
	})
	addr := startPreAuthTestService(t, preAuthTestOptions{idleTimeout: idleTimeout, masquerade: masquerade})
	conn, cc := dialMasqueradeClient(t, addr)
	start := time.Now()
	stayOpen := func(d time.Duration, what string) {
		t.Helper()
		select {
		case <-conn.Context().Done():
			t.Fatalf("%s：连接开了 %v 被关（空闲时限 %v）", what, time.Since(start), idleTimeout)
		case <-time.After(d):
		}
	}

	var releaseOnce sync.Once
	unhold := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unhold)
	held := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://hy2.test/hold", nil)
		if err == nil {
			var resp *http.Response
			if resp, err = cc.RoundTrip(req); err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusNoContent {
					err = fmt.Errorf("状态码 %d", resp.StatusCode)
				}
			}
		}
		held <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("在途请求没到伪装站")
	}
	// 在途请求拖过 3 个空闲时限。
	stayOpen(3*idleTimeout, "请求在途")
	unhold()
	if err := <-held; err != nil {
		t.Fatalf("在途请求失败：%v", err)
	}

	// 之后每隔三分之一个空闲时限来一个请求，再撑 4 个空闲时限。
	for steady := time.Now(); time.Since(steady) < 4*idleTimeout; {
		masqueradeGet(t, cc, "/")
		stayOpen(idleTimeout/3, "伪装站持续有请求")
	}
	masqueradeGet(t, cc, "/")
	if err := conn.Context().Err(); err != nil {
		t.Fatalf("伪装站一直在服务，连接开了 %v 被关：%v", time.Since(start), err)
	}
}

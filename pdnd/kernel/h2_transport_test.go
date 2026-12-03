package kernel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"github.com/aegispanel/nodeagent/kernel/transport/httpstream"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/google/uuid"
)

// h2TestEnv 是一个开着 TLS + h2 传输的 VLESS 入站，上游是回声服务。
type h2TestEnv struct {
	port int
	id   uuid.UUID
}

func startVLESSH2(t *testing.T, extra map[string]any) h2TestEnv {
	t.Helper()
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.Close() })
	go func() {
		for {
			conn, acceptErr := upstream.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	port := reserveTCPPort(t)
	certPath, keyPath := testXHTTPServerCertFiles(t)
	id := uuid.New()
	raw := map[string]any{"network": "h2", "tls": true, "cert_path": certPath, "key_path": keyPath, "path": "/h2tun", "host": "node.example.com"}
	for key, value := range extra {
		raw[key] = value
	}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "vless", Listen: "127.0.0.1", Port: port, Raw: raw}}
	adapterValue, err := newVLESSAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter := adapterValue.(*vlessAdapter)
	if err := adapter.Validate(spec); err != nil {
		t.Fatal(err)
	}
	if err := adapter.AddUsers([]core.User{{ID: 4242, UUID: id.String()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &vlessTestPlane{target: socksAddr(upstream.Addr())}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	return h2TestEnv{port: port, id: id}
}

func (e h2TestEnv) vlessHeader() []byte {
	header := []byte{vlessVersion}
	header = append(header, e.id[:]...)
	return append(header, 0, vlessTCP, 0x01, 0xbb, 1, 127, 0, 0, 1)
}

// 一个标准 h2 客户端对 /h2tun 发 PUT：请求体是上行，响应体是下行，两个方向各来回两次，证明是双向流。
func TestVLESSNativeH2TLSLoopback(t *testing.T) {
	env := startVLESSH2(t, nil)
	transport := h2TLSTestTransport()
	defer transport.CloseIdleConnections()

	pipeReader, pipeWriter := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, fmt.Sprintf("https://127.0.0.1:%d/h2tun", env.port), pipeReader)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "node.example.com"
	first := []byte("native-vless-h2-first")
	go func() { _, _ = pipeWriter.Write(append(env.vlessHeader(), first...)) }()
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ProtoMajor != 2 {
		t.Fatalf("h2 状态 %d，协议 HTTP/%d", response.StatusCode, response.ProtoMajor)
	}
	got := make([]byte, 2+len(first))
	if _, err := io.ReadFull(response.Body, got); err != nil {
		t.Fatal(err)
	}
	if got[0] != vlessVersion || got[1] != 0 || !bytes.Equal(got[2:], first) {
		t.Fatalf("第一轮回声错误：%q", got)
	}
	// 同一条流上再来一轮，且这次数据比一个 TLS 记录大
	second := bytes.Repeat([]byte("second-round|"), 4096)
	go func() { _, _ = pipeWriter.Write(second) }()
	got = make([]byte, len(second))
	if _, err := io.ReadFull(response.Body, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, second) {
		t.Fatal("第二轮回声内容不一致")
	}
	_ = pipeWriter.Close()
}

// path 不对、host 不对、HTTP/1.1 都得是普通的 404，不能泄露这是代理。
func TestVLESSNativeH2RejectsStrangers(t *testing.T) {
	env := startVLESSH2(t, nil)
	transport := h2TLSTestTransport()
	defer transport.CloseIdleConnections()
	send := func(path, host string) int {
		request, err := http.NewRequest(http.MethodPut, fmt.Sprintf("https://127.0.0.1:%d%s", env.port, path), bytes.NewReader(env.vlessHeader()))
		if err != nil {
			t.Fatal(err)
		}
		request.Host = host
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode
	}
	if got := send("/other", "node.example.com"); got != http.StatusNotFound {
		t.Errorf("错误路径应 404，得到 %d", got)
	}
	if got := send("/h2tun", "evil.example.com"); got != http.StatusNotFound {
		t.Errorf("错误 host 应 404，得到 %d", got)
	}
	if got := send("/h2tun/", "node.example.com"); got != http.StatusNotFound {
		t.Errorf("路径只匹配精确值，/h2tun/ 应 404，得到 %d", got)
	}

	// HTTP/1.1（ALPN 选 http/1.1）：能握手、像网站一样回 404，而不是断开
	conn, err := tls.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", env.port), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}) //nolint:gosec // 测试证书
	if err != nil {
		t.Fatalf("http/1.1 客户端应能握手: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(conn, "GET /h2tun HTTP/1.1\r\nHost: node.example.com\r\nConnection: close\r\n\r\n")
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(status, "404") {
		t.Fatalf("HTTP/1.1 请求应得到 404，得到 %q err=%v", status, err)
	}
}

// 连接的远端地址必须是真实客户端地址（设备数限制与在线上报按它归并），不是固定串。
func TestServeNativeH2ReportsRealRemoteAddr(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan [2]string, 1)
	server, err := serveNativeH2(ln, "/", nil, func(_ context.Context, conn net.Conn) {
		defer conn.Close()
		seen <- [2]string{conn.RemoteAddr().String(), conn.LocalAddr().String()}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	transport := h2cTestTransport(nil)
	defer transport.CloseIdleConnections()
	request, _ := http.NewRequest(http.MethodPut, "http://"+ln.Addr().String()+"/", strings.NewReader("x"))
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	select {
	case addrs := <-seen:
		if ip := remoteIP(httpstream.H2Addr(addrs[0])); ip != "127.0.0.1" {
			t.Fatalf("远端 IP = %q，应是 127.0.0.1（%q）", ip, addrs[0])
		}
		if !strings.HasPrefix(addrs[1], "127.0.0.1:") {
			t.Fatalf("本地地址 = %q", addrs[1])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("onConn 没被调用")
	}
}

// 协议层给「连上了却不发请求头」的连接挂 10 秒读超时；h2 的连接要真的遵守，否则这种连接永远占着 goroutine。
func TestH2DuplexConnReadDeadline(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	server, err := serveNativeH2(ln, "/", nil, func(_ context.Context, conn net.Conn) {
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		_, readErr := conn.Read(make([]byte, 1))
		result <- readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	transport := h2cTestTransport(nil)
	defer transport.CloseIdleConnections()
	pipeReader, pipeWriter := io.Pipe() // 请求体永远不写
	defer pipeWriter.Close()
	request, _ := http.NewRequest(http.MethodPut, "http://"+ln.Addr().String()+"/", pipeReader)
	go func() {
		if response, err := transport.RoundTrip(request); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("读超时后 Read 应返回错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("读截止时间没生效，Read 一直阻塞")
	}
}

// 读截止时间被清掉（协议层读完请求头后会清）之后，长流不能再被误关。
func TestH2DuplexConnClearedDeadlineKeepsStream(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan string, 1)
	server, err := serveNativeH2(ln, "/", nil, func(_ context.Context, conn net.Conn) {
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		_ = conn.SetReadDeadline(time.Time{})
		buf := make([]byte, 5)
		if _, err := io.ReadFull(conn, buf); err != nil {
			result <- "read error: " + err.Error()
			return
		}
		result <- string(buf)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	transport := h2cTestTransport(nil)
	defer transport.CloseIdleConnections()
	pipeReader, pipeWriter := io.Pipe()
	defer pipeWriter.Close()
	request, _ := http.NewRequest(http.MethodPut, "http://"+ln.Addr().String()+"/", pipeReader)
	go func() {
		if response, err := transport.RoundTrip(request); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}()
	time.Sleep(400 * time.Millisecond) // 比被清掉的截止时间晚
	_, _ = pipeWriter.Write([]byte("hello"))
	select {
	case got := <-result:
		if got != "hello" {
			t.Fatalf("清掉截止时间后流仍应可用，得到 %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("超时")
	}
}

// 三个协议的 Validate 都接受 h2，并拒绝坏 path。
func TestH2NetworkValidatedByAllProtocols(t *testing.T) {
	cases := map[string]func(InboundSpec) Adapter{
		"vless": func(s InboundSpec) Adapter { a, _ := newVLESSAdapter(s); return a },
		"vmess": func(s InboundSpec) Adapter { a, _ := newVMessAdapter(s); return a },
		"trojan": func(s InboundSpec) Adapter {
			a, _ := newTrojanAdapter(s)
			return a
		},
	}
	for protocol, build := range cases {
		t.Run(protocol, func(t *testing.T) {
			good := InboundSpec{Config: core.InboundConfig{Protocol: protocol, Listen: "127.0.0.1", Port: 8443, Raw: map[string]any{"network": "h2", "path": "/x"}}}
			if err := build(good).Validate(good); err != nil {
				t.Fatalf("h2 应被接受: %v", err)
			}
			badPath := InboundSpec{Config: core.InboundConfig{Protocol: protocol, Listen: "127.0.0.1", Port: 8443, Raw: map[string]any{"network": "h2", "path": "no-slash"}}}
			if err := build(badPath).Validate(badPath); err == nil {
				t.Fatal("坏 path 应被拒绝")
			}
		})
	}
}

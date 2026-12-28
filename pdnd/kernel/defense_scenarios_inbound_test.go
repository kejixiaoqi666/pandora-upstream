package kernel

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// DEF-101：每个信号场景都要经真实入站触发一次，而不只是在映射表里查一行。
// 每个子用例都换一个全新的引擎（newTestGuard），对真实的 Trojan / REALITY 入站做一次对应动作，
// 等 ScenarioCounts 里对应场景增加。子用例不并行：ScenarioCounts 是进程级计数，回落类子用例
// 顺带也会产生 protocol_garbage 等信号，并行会让别的子用例的等待被它们满足。
//
// 写死的时限与字节上限经包级变量调小（inboundHandshakeTimeout、probeFallbackMaxUpload、
// probeFallbackMaxDownload），所以整组不等 10 秒握手超时、也不灌几十 MB。

// dsWaitTimeout 是等一条信号的兜底上限；正常在毫秒级到达。
const dsWaitTimeout = 5 * time.Second

// dsFallbackCap 是本组用例里回落上下行上限调成的值。
const dsFallbackCap = 64 << 10

// dsSetFallbackCaps 把回落的上下行上限调小，结束后还原。要在起入站之前调。
func dsSetFallbackCaps(t *testing.T) {
	t.Helper()
	up, down := probeFallbackMaxUpload, probeFallbackMaxDownload
	// 调小之前先钉住缺省值：用例只验调小后的行为，缺省值被改大就只能在这里发现
	if up != 4<<20 || down != 32<<20 || inboundHandshakeTimeout != 10*time.Second {
		t.Fatalf("缺省值变了：上行上限 %d、下行上限 %d、握手超时 %v，应为 4MB、32MB、10 秒", up, down, inboundHandshakeTimeout)
	}
	probeFallbackMaxUpload, probeFallbackMaxDownload = dsFallbackCap, dsFallbackCap
	t.Cleanup(func() { probeFallbackMaxUpload, probeFallbackMaxDownload = up, down })
}

// dsDrain 读到对端关或出错（带兜底截止时间），让服务端那一侧的会话自然收尾。
func dsDrain(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(dsWaitTimeout))
	_, _ = io.Copy(io.Discard, conn)
}

// dsDialRaw 建一条不握 TLS 的 TCP 连接。
func dsDialRaw(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// dsDialTLS 以探测方身份握 TLS，返回协商出的 ALPN 对应的连接。
func dsDialTLS(t *testing.T, addr string, alpn []string) *tls.Conn {
	t.Helper()
	raw := dsDialRaw(t, addr)
	conn := tls.Client(raw, &tls.Config{ServerName: "localhost", InsecureSkipVerify: true, NextProtos: alpn}) //nolint:gosec -- 测试证书。
	_ = conn.SetDeadline(time.Now().Add(dsWaitTimeout))
	if err := conn.Handshake(); err != nil {
		t.Fatalf("TLS 握手失败：%v", err)
	}
	if got := conn.ConnectionState().NegotiatedProtocol; got != alpn[0] {
		t.Fatalf("协商出 ALPN %q，期望 %q", got, alpn[0])
	}
	return conn
}

// dsStartReality 起一个按生产接线上报握手失败的 REALITY 监听器（错误处理器是
// connErrorReporter.realityHandshake），dest 是回落目标。收尾等 Accept 循环退出再换回全局引擎
// （t.Cleanup 后进先出，调用方要先 newTestGuard 再调它）。
func dsStartReality(t *testing.T, dest string) string {
	t.Helper()
	priv := make([]byte, 32)
	for i := range priv {
		priv[i] = byte(i + 7)
	}
	spec := RealityServerConfig{Dest: dest, ServerNames: map[string]bool{"dest.example.com": true}, PrivateKey: priv, ShortIDs: map[[8]byte]bool{{0x12, 0x34}: true}}
	ln, err := ListenReality("tcp", "127.0.0.1:0", spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	ln.SetHandshakeErrorHandler(connErrorReporter{tag: "ds-reality", protocol: "vless"}.realityHandshake)
	acceptDone := make(chan struct{})
	t.Cleanup(func() {
		_ = ln.Close()
		<-acceptDone
	})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return ln.Addr().String()
}

// dsStartSink 起一个只读不写的 TCP 服务，当裸转发回落的目标。
func dsStartSink(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return ln.Addr().String()
}

// dsStartSite 起一个明文 HTTP 回落站点：/up 读完请求体，/down 下发 16 倍上限的正文。
func dsStartSite(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("d"), 16*dsFallbackCap)
	srv := &http.Server{ErrorLog: neutralHTTPErrorLog, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/up":
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, "ok")
		case "/down":
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// dsSiteRequest 经 Trojan 回落向站点发一个请求，读完响应（出错也算收尾），返回读到的字节数
// （h2 是响应正文，HTTP/1.1 是连接上的全部字节）。h2 为真时讲 HTTP/2，否则在 TLS 上手写
// HTTP/1.1（这一路是裸字节转发）。
func dsSiteRequest(t *testing.T, addr string, h2 bool, method, path string, upload int) int64 {
	t.Helper()
	if h2 {
		conn := dsDialTLS(t, addr, []string{"h2", "http/1.1"})
		var body io.Reader
		if upload > 0 {
			body = bytes.NewReader(bytes.Repeat([]byte("u"), upload))
		}
		req, err := http.NewRequest(method, "https://localhost"+path, body)
		if err != nil {
			t.Fatal(err)
		}
		tr := h2OverConn(conn)
		defer tr.CloseIdleConnections()
		var n int64
		if resp, err := tr.RoundTrip(req); err == nil {
			n, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		_ = conn.Close()
		return n
	}
	conn := dsDialTLS(t, addr, []string{"http/1.1"})
	head := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\nContent-Length: %d\r\n\r\n", method, path, upload)
	go func() {
		_, _ = io.WriteString(conn, head)
		_, _ = conn.Write(bytes.Repeat([]byte("u"), upload))
	}()
	_ = conn.SetReadDeadline(time.Now().Add(dsWaitTimeout))
	n, _ := io.Copy(io.Discard, conn)
	_ = conn.Close()
	return n
}

func TestDefenseScenariosThroughRealInbounds(t *testing.T) {
	t.Run("tls_garbage", func(t *testing.T) {
		newTestGuard(t)
		addr, _ := startProbeInbound(t, "trojan", nil, nil)
		before := ScenarioCounts()
		conn := dsDialRaw(t, addr)
		_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
		dsDrain(conn)
		scenarioWait(t, ScenarioTLSGarbage, before, dsWaitTimeout)
	})

	t.Run("handshake_reset", func(t *testing.T) {
		newTestGuard(t)
		addr, _ := startProbeInbound(t, "trojan", nil, nil)
		before := ScenarioCounts()
		conn := dsDialRaw(t, addr)
		// 只有一个 TLS 握手记录头（声明 64 字节正文），随即断开。
		_, _ = conn.Write([]byte{0x16, 0x03, 0x01, 0x00, 0x40})
		_ = conn.Close()
		scenarioWait(t, ScenarioHandshakeReset, before, dsWaitTimeout)
	})

	t.Run("auth_fail", func(t *testing.T) {
		newTestGuard(t)
		addr, _ := startProbeInbound(t, "trojan", nil, nil)
		before := ScenarioCounts()
		conn := dsDialTLS(t, addr, []string{"http/1.1"})
		// 格式合法（56 位 hex + CRLF）但口令不对。
		_, _ = io.WriteString(conn, strings.Repeat("0", 56)+"\r\n")
		_ = conn.Close()
		scenarioWait(t, ScenarioAuthFail, before, dsWaitTimeout)
	})

	t.Run("protocol_garbage", func(t *testing.T) {
		newTestGuard(t)
		addr, _ := startProbeInbound(t, "trojan", nil, nil)
		before := ScenarioCounts()
		conn := dsDialTLS(t, addr, []string{"http/1.1"})
		_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
		dsDrain(conn)
		_ = conn.Close()
		scenarioWait(t, ScenarioProtocolGarbage, before, dsWaitTimeout)
	})

	t.Run("reality_reject", func(t *testing.T) {
		newTestGuard(t)
		addr := dsStartReality(t, startProbeDest(t))
		before := ScenarioCounts()
		conn := dsDialRaw(t, addr)
		_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: dest.example.com\r\n\r\n")
		dsDrain(conn)
		scenarioWait(t, ScenarioRealityReject, before, dsWaitTimeout)
	})

	t.Run("handshake_throttled", func(t *testing.T) {
		g, _ := newTestGuard(t, allEnforce)
		addr, _ := startProbeInbound(t, "trojan", nil, nil)
		failN(g, "127.0.0.1", int(sourceDegradeFails)) // 分数到降级线：L2
		if lvl := levelOfSource(g, "127.0.0.1"); lvl != 2 {
			t.Fatalf("来源应已降级到 L2，实际 L%d", lvl)
		}
		before := ScenarioCounts()
		// 占满降级来源的握手名额：连上不说话，握手一直挂着（握手时限仍是 10 秒）。
		for i := 0; i < sourceHandshakeMaxDegraded; i++ {
			dsDialRaw(t, addr)
		}
		if ok, why := waitFor(dsWaitTimeout, func() (bool, string) {
			n, _ := handshakesOf(g, "127.0.0.1")
			return n == sourceHandshakeMaxDegraded, fmt.Sprintf("在途握手 %d", n)
		}); !ok {
			t.Fatalf("降级来源的前 %d 条握手应都拿到名额：%s", sourceHandshakeMaxDegraded, why)
		}
		if d := ScenarioCounts()[ScenarioHandshakeThrottled] - before[ScenarioHandshakeThrottled]; d != 0 {
			t.Fatalf("名额没满时不该限流，已记 %d 条 handshake_throttled", d)
		}
		dsDrain(dsDialRaw(t, addr)) // 再来一条：应当场被拒、关掉
		scenarioWait(t, ScenarioHandshakeThrottled, before, dsWaitTimeout)
	})

	t.Run("slow_handshake", func(t *testing.T) {
		newTestGuard(t)
		const timeout = 200 * time.Millisecond
		prev := inboundHandshakeTimeout
		inboundHandshakeTimeout = timeout
		t.Cleanup(func() { inboundHandshakeTimeout = prev })
		addr, _ := startProbeInbound(t, "trojan", nil, nil)
		before := ScenarioCounts()
		start := time.Now()
		dsDialRaw(t, addr) // 连上什么都不发
		scenarioWait(t, ScenarioSlowHandshake, before, dsWaitTimeout)
		if elapsed := time.Since(start); elapsed < timeout {
			t.Fatalf("握手时限 %v，信号在 %v 就记了：应等到时限才判慢握手", timeout, elapsed)
		}
	})

	t.Run("fallback_abuse", func(t *testing.T) {
		over := 2 * dsFallbackCap
		t.Run("bare_relay_upload", func(t *testing.T) {
			newTestGuard(t)
			dsSetFallbackCaps(t)
			addr := dsStartReality(t, dsStartSink(t))
			before := ScenarioCounts()
			conn := dsDialRaw(t, addr)
			go func() {
				_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: dest.example.com\r\n\r\n")
				_, _ = conn.Write(bytes.Repeat([]byte("u"), over))
			}()
			dsDrain(conn)
			scenarioWait(t, ScenarioFallbackAbuse, before, dsWaitTimeout)
		})
		for _, tc := range []struct {
			name   string
			h2     bool
			method string
			path   string
			upload int
		}{
			{name: "site_upload_h1", method: http.MethodPost, path: "/up", upload: over},
			{name: "site_upload_h2", h2: true, method: http.MethodPost, path: "/up", upload: over},
			{name: "site_download_h1", method: http.MethodGet, path: "/down"},
			{name: "site_download_h2", h2: true, method: http.MethodGet, path: "/down"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				newTestGuard(t)
				dsSetFallbackCaps(t)
				site := dsStartSite(t)
				addr, _ := startProbeInbound(t, "trojan", map[string]any{"fallback": site}, nil)
				// 对照：上限以内的请求照常走回落、不记信号。
				before := ScenarioCounts()
				dsSiteRequest(t, addr, tc.h2, http.MethodPost, "/up", dsFallbackCap/2)
				scenarioWait(t, ScenarioProtocolGarbage, before, dsWaitTimeout)
				if d := ScenarioCounts()[ScenarioFallbackAbuse] - before[ScenarioFallbackAbuse]; d != 0 {
					t.Fatalf("上限以内的回落请求记了 %d 条 fallback_abuse", d)
				}
				before = ScenarioCounts()
				got := dsSiteRequest(t, addr, tc.h2, tc.method, tc.path, tc.upload)
				scenarioWait(t, ScenarioFallbackAbuse, before, dsWaitTimeout)
				// 下行撞上限就断：探测方拿到的不超过上限（HTTP/1.1 另带一段响应头）。
				if tc.upload == 0 && got > dsFallbackCap+4<<10 {
					t.Fatalf("下行上限 %d，探测方却读到 %d 字节", dsFallbackCap, got)
				}
			})
		}
	})
}

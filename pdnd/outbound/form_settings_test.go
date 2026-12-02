package outbound

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

// 面板后台「代理出站」表单生成的 settings（server、server_port、username、password，
// HTTPS 另有 tls、server_name、insecure）必须能被这里的出站原样读懂并真的连通。
// 下面的 JSON 键名与 panel/frontend 的 outboundProxy.ts（applyProxyForm）逐字对应；
// 代理都是回环上真实监听的 TCP 服务，不是 net.Pipe 桩，走完整的握手与认证。

// formSettings 把表单输出的 JSON 解成出站收到的 settings（数字经 JSON 变成 float64，与面板下发一致）。
func formSettings(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func dialThrough(t *testing.T, typ, settingsJSON string) (net.Conn, error) {
	t.Helper()
	o, err := New(Options{Tag: "relay", Type: typ, Settings: formSettings(t, settingsJSON), Dialer: NewDirect("direct", "", nil)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return o.DialTCP(ctx, M.ParseSocksaddrHostPort("target.example", 443))
}

// serveSOCKS5Auth 是一个要求用户名密码认证（RFC 1929）的 SOCKS5 服务，通过后回 READY。
func serveSOCKS5Auth(t *testing.T, ln net.Listener, user, pass string, result chan<- string) {
	t.Helper()
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	head := make([]byte, 2)
	if _, err := io.ReadFull(conn, head); err != nil {
		return
	}
	methods := make([]byte, head[1])
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	if !strings.Contains(string(methods), "\x02") {
		_, _ = conn.Write([]byte{5, 0xff})
		result <- "no-auth-method"
		return
	}
	_, _ = conn.Write([]byte{5, 2})
	ver := make([]byte, 2)
	if _, err := io.ReadFull(conn, ver); err != nil {
		return
	}
	u := make([]byte, ver[1])
	_, _ = io.ReadFull(conn, u)
	pl := make([]byte, 1)
	_, _ = io.ReadFull(conn, pl)
	p := make([]byte, pl[0])
	_, _ = io.ReadFull(conn, p)
	if string(u) != user || string(p) != pass {
		_, _ = conn.Write([]byte{1, 1})
		result <- "bad-credentials"
		return
	}
	_, _ = conn.Write([]byte{1, 0})
	req := make([]byte, 4)
	if _, err := io.ReadFull(conn, req); err != nil {
		return
	}
	var host string
	switch req[3] {
	case 3:
		l := make([]byte, 1)
		_, _ = io.ReadFull(conn, l)
		h := make([]byte, l[0])
		_, _ = io.ReadFull(conn, h)
		host = string(h)
	default:
		return
	}
	port := make([]byte, 2)
	_, _ = io.ReadFull(conn, port)
	_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	_, _ = conn.Write([]byte("READY"))
	result <- host + ":" + strconv.Itoa(int(port[0])<<8|int(port[1]))
}

func TestFormSettingsSOCKS5ConnectsWithCredentials(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	result := make(chan string, 1)
	go serveSOCKS5Auth(t, ln, "alice", "p@ss:w0rd", result)
	port := ln.Addr().(*net.TCPAddr).Port

	conn, err := dialThrough(t, "socks", `{"server":"127.0.0.1","server_port":`+strconv.Itoa(port)+`,"username":"alice","password":"p@ss:w0rd"}`)
	if err != nil {
		t.Fatalf("表单生成的 SOCKS5 settings 应能连通：%v", err)
	}
	defer conn.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "READY" {
		t.Fatalf("隧道内读到 %q err=%v", buf, err)
	}
	if got := <-result; got != "target.example:443" {
		t.Fatalf("代理收到的目标 = %q", got)
	}
}

func TestFormSettingsSOCKS5WrongPasswordFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	result := make(chan string, 1)
	go serveSOCKS5Auth(t, ln, "alice", "right", result)
	port := ln.Addr().(*net.TCPAddr).Port
	if conn, err := dialThrough(t, "socks", `{"server":"127.0.0.1","server_port":`+strconv.Itoa(port)+`,"username":"alice","password":"wrong"}`); err == nil {
		conn.Close()
		t.Fatal("密码不对应当连不上")
	}
	if got := <-result; got != "bad-credentials" {
		t.Fatalf("代理侧结论 = %q", got)
	}
}

// connectProxy 是回环上的 HTTP CONNECT 代理，要求 Basic 认证；记录收到的目标。
func connectProxy(t *testing.T, user, pass string, seen chan<- string) http.Handler {
	t.Helper()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") != want {
			w.WriteHeader(http.StatusProxyAuthRequired)
			seen <- "rejected"
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("不能接管连接")
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\nREADY")
		_ = rw.Flush()
		seen <- r.Host
	})
}

func TestFormSettingsHTTPConnectsWithBasicAuth(t *testing.T) {
	seen := make(chan string, 1)
	srv := httptest.NewServer(connectProxy(t, "bob", "s3cret", seen))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	conn, err := dialThrough(t, "http", `{"server":"127.0.0.1","server_port":`+strconv.Itoa(port)+`,"username":"bob","password":"s3cret"}`)
	if err != nil {
		t.Fatalf("表单生成的 HTTP settings 应能连通：%v", err)
	}
	defer conn.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(bufio.NewReader(conn), buf); err != nil || string(buf) != "READY" {
		t.Fatalf("隧道内读到 %q err=%v", buf, err)
	}
	if got := <-seen; got != "target.example:443" {
		t.Fatalf("代理收到的目标 = %q", got)
	}
}

func TestFormSettingsHTTPSHonoursTLSKeys(t *testing.T) {
	seen := make(chan string, 2)
	srv := httptest.NewUnstartedServer(connectProxy(t, "bob", "s3cret", seen))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	port := strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)

	// 表单里勾了「跳过证书校验」：自签证书的 HTTPS 代理能连通
	conn, err := dialThrough(t, "http", `{"server":"127.0.0.1","server_port":`+port+`,"username":"bob","password":"s3cret","tls":true,"server_name":"proxy.example.com","insecure":true}`)
	if err != nil {
		t.Fatalf("表单生成的 HTTPS settings（跳过校验）应能连通：%v", err)
	}
	defer conn.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "READY" {
		t.Fatalf("隧道内读到 %q err=%v", buf, err)
	}
	if got := <-seen; got != "target.example:443" {
		t.Fatalf("代理收到的目标 = %q", got)
	}

	// 没勾「跳过证书校验」：证书不受信任，必须连不上（证明 insecure 键真的在起作用，不是什么都放行）
	if conn2, err := dialThrough(t, "http", `{"server":"127.0.0.1","server_port":`+port+`,"username":"bob","password":"s3cret","tls":true,"server_name":"proxy.example.com"}`); err == nil {
		conn2.Close()
		t.Fatal("不跳过校验时自签证书应被拒绝")
	}
}

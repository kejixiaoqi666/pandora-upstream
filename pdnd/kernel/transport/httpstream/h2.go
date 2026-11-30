package httpstream

import (
	"context"
	"fmt"
	"github.com/aegispanel/nodeagent/kernel/base"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// h2 传输（Xray 的 network=h2，sing-box 与 mihomo 叫 http / h2）：客户端对配置的 path 发一个
// HTTP/2 请求（方法不限，Xray 与 sing-box 用 PUT），请求体是上行字节流，响应体是下行字节流。
// 和 gRPC 不同，两个方向都不分帧、不套 protobuf，字节原样进出。
//
// 承载：TLS 连接按 ALPN 协商 h2（同时宣告 http/1.1，那条路上的请求一律 404，像普通网站）；
// REALITY 解出的流与明文由客户端直接发 HTTP/2 连接前言（prior knowledge），见 inboundH2Protocols。

// IsH2Network 报告 network 是不是 h2 传输。
func IsH2Network(network string) bool { return strings.EqualFold(strings.TrimSpace(network), "h2") }

const (
	h2MaxPathBytes = 512
	h2MaxHosts     = 16
)

// ParseH2Transport 取 path（缺省 "/"）与允许的 :authority 名单。名单为空表示不检查。
// host 可以写几个，逗号分隔，与 Xray 的 host 列表同义；没有退回 server_name 的做法（ws 有，h2 没有）：
// 客户端不配 host 时 :authority 就是 SNI，服务端没配 host 也就不查，退回只会误拒配了不同 host 的客户端。
func ParseH2Transport(raw map[string]any) (path string, hosts []string, err error) {
	path = strings.TrimSpace(base.RawString(raw, "path"))
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\r\n") || len(path) > h2MaxPathBytes {
		return "", nil, fmt.Errorf("h2 path must begin with / , contain no control characters and be at most %d bytes", h2MaxPathBytes)
	}
	for _, host := range strings.Split(base.RawString(raw, "host"), ",") {
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		if strings.ContainsAny(host, "\r\n") {
			return "", nil, fmt.Errorf("h2 host contains control characters")
		}
		hosts = append(hosts, host)
	}
	if len(hosts) > h2MaxHosts {
		return "", nil, fmt.Errorf("h2 host list is limited to %d names", h2MaxHosts)
	}
	return path, hosts, nil
}

// H2Addr 是 h2 连接的地址。远端地址必须是真实的客户端地址：设备数限制与在线上报按它归并。
type H2Addr string

func (a H2Addr) Network() string { return "tcp" }
func (a H2Addr) String() string  { return string(a) }

// h2DuplexConn 把一个 HTTP/2 流（请求体读、响应体写）包成 net.Conn。
type h2DuplexConn struct {
	ctx    context.Context
	body   io.ReadCloser
	writer http.ResponseWriter
	local  net.Addr
	remote net.Addr

	writeMu sync.Mutex
	mu      sync.Mutex
	timer   *time.Timer
}

func newH2DuplexConn(ctx context.Context, body io.ReadCloser, writer http.ResponseWriter, local, remote net.Addr) *h2DuplexConn {
	return &h2DuplexConn{ctx: ctx, body: body, writer: writer, local: local, remote: remote}
}

func (c *h2DuplexConn) Read(p []byte) (int, error) {
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	default:
	}
	return c.body.Read(p)
}

func (c *h2DuplexConn) Write(p []byte) (int, error) {
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	default:
	}
	// ResponseWriter 不许并发写；每次写完立刻 Flush，下行不能攒在缓冲里。
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	n, err := c.writer.Write(p)
	if flusher, ok := c.writer.(http.Flusher); ok {
		flusher.Flush()
	}
	return n, err
}

func (c *h2DuplexConn) Close() error {
	c.stopTimer()
	return c.body.Close()
}

func (c *h2DuplexConn) LocalAddr() net.Addr  { return c.local }
func (c *h2DuplexConn) RemoteAddr() net.Addr { return c.remote }

// SetReadDeadline 到点就关请求体，卡在 Read 里的 goroutine 随之返回错误。协议层靠它给
// 「连上了却不发请求头」的连接限时（各协议读请求头 10 秒）；之后清掉截止时间就不会再误伤长流。
// 没有写超时：下行写不出去时流控会挡住，由连接空闲与对端复位收场。
func (c *h2DuplexConn) SetReadDeadline(t time.Time) error {
	c.stopTimer()
	if t.IsZero() {
		return nil
	}
	wait := time.Until(t)
	if wait <= 0 {
		_ = c.body.Close()
		return nil
	}
	c.mu.Lock()
	c.timer = time.AfterFunc(wait, func() { _ = c.body.Close() })
	c.mu.Unlock()
	return nil
}

func (c *h2DuplexConn) SetDeadline(t time.Time) error    { return c.SetReadDeadline(t) }
func (c *h2DuplexConn) SetWriteDeadline(time.Time) error { return nil }

func (c *h2DuplexConn) stopTimer() {
	c.mu.Lock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.mu.Unlock()
}

// H2Handler 返回 h2 承载的 http.Handler。path 与 hosts 对不上、或不是 HTTP/2 的请求回 404
// （HTTP/1.1 流不了双向数据，也没有任何标准客户端会这样来）。onConn 阻塞到会话结束：
// 处理函数一返回，这条流就结束了。
// onConn 为 nil 时返回 nil（调用方据此拒绝）。
func H2Handler(path string, hosts []string, onConn func(context.Context, net.Conn)) http.Handler {
	if onConn == nil {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.ProtoMajor < 2 || req.URL == nil || req.URL.Path != path || !base.RequestHostMatchesAny(req.Host, hosts) {
			http.NotFound(w, req)
			return
		}
		w.WriteHeader(http.StatusOK)
		// 响应头要先发出去：客户端等到响应头才认为流已建立，才会开始读下行。
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		local, _ := req.Context().Value(http.LocalAddrContextKey).(net.Addr)
		if local == nil {
			local = H2Addr("pandora-h2")
		}
		onConn(req.Context(), newH2DuplexConn(req.Context(), req.Body, w, local, H2Addr(req.RemoteAddr)))
	})
}

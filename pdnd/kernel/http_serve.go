package kernel

import (
	"context"
	"fmt"
	"net"
	"net/http"

	"github.com/aegispanel/nodeagent/kernel/transport/httpstream"
	"github.com/aegispanel/nodeagent/kernel/transport/reality"
	"github.com/aegispanel/nodeagent/kernel/transport/xhttp"
)

// 本文件是传输包与内核之间的胶水（分层守卫里的装配文件）：h2 与 gRPC 传输只提供
// http.Handler，这里把它们挂到统一构造的 http.Server 上，传输包因此不依赖内核的
// 防御、回落与握手限时。

// serveInboundHTTP 把一个承载处理器挂到 listener 上：统一的 http.Server 构造（握手限时、
// 空闲回收、错误日志）加 HTTP/2 协议集。handler 为 nil（传输拒绝了参数）时报错。
func serveInboundHTTP(listener net.Listener, handler http.Handler, drainH2 bool) (*http.Server, error) {
	if listener == nil || handler == nil {
		return nil, fmt.Errorf("native http server requires listener and handler")
	}
	server := newInboundHTTPServer(handler, 64<<10)
	server.Protocols = inboundH2Protocols()
	go func() {
		err := server.Serve(listener)
		// 交接提交只关闭旧监听。让标准库对已有 h2 连接发 GOAWAY，
		// 新流改拨新代，旧流仍由原适配器处理，最终关闭仍归适配器。
		if drainH2 && err != http.ErrServerClosed {
			_ = server.Shutdown(context.Background())
		}
	}()
	return server, nil
}

// serveNativeH2 在 listener 上起 h2 承载（传输见 httpstream.H2Handler）。
func serveNativeH2(listener net.Listener, path string, hosts []string, onConn func(context.Context, net.Conn)) (*http.Server, error) {
	return serveInboundHTTP(listener, httpstream.H2Handler(path, hosts, onConn), true)
}

// serveNativeGRPC 在 listener 上起 gRPC 承载，:authority 只认 host。
func serveNativeGRPC(listener net.Listener, path, host string, maxFrame uint32, onConn func(context.Context, net.Conn)) (*http.Server, error) {
	return serveInboundHTTP(listener, httpstream.GRPCHandler(path, host, maxFrame, onConn), false)
}

// serveNativeGRPCHosts 同 serveNativeGRPC，:authority 可以是几个名字之一。
func serveNativeGRPCHosts(listener net.Listener, path string, hosts []string, maxFrame uint32, onConn func(context.Context, net.Conn)) (*http.Server, error) {
	return serveInboundHTTP(listener, httpstream.GRPCHostsHandler(path, hosts, maxFrame, onConn), false)
}

// serveXHTTP 在 listener 上起 XHTTP 承载（HTTP/1.1 与 h2，REALITY 解出的流把会话信息挂进请求上下文）。
// 调用方负责返回的 http.Server 的关闭。
func serveXHTTP(s xhttp.Server, listener net.Listener) (*http.Server, error) {
	if listener == nil {
		return nil, fmt.Errorf("xhttp listener 不能为空")
	}
	if s.Handler == nil {
		return nil, fmt.Errorf("xhttp handler 不能为空")
	}
	server := newInboundHTTPServer(s, s.Config.ServerMaxHeaderBytes)
	server.Protocols = inboundH2Protocols()
	server.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		if session, ok := InspectRealityConn(conn); ok {
			return reality.WithSession(ctx, session)
		}
		return ctx
	}
	go func() { _ = server.Serve(listener) }()
	return server, nil
}

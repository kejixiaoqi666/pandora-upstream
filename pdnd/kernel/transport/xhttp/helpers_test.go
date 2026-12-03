package xhttp

import (
	"context"
	"net"
	"net/http"
)

// h2cTestTransport 是只讲明文 HTTP/2（prior knowledge）的客户端，URL 用 http://。
func h2cTestTransport(dial func(ctx context.Context, network, address string) (net.Conn, error)) *http.Transport {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return &http.Transport{Protocols: p, DialContext: dial}
}

// serveXHTTP 在 listener 上起 HTTP/1.1 与明文 h2 的 XHTTP 服务（内核里的托管见 kernel/http_serve.go）。
func serveXHTTP(s Server, listener net.Listener) (*http.Server, error) {
	server := &http.Server{Handler: s, MaxHeaderBytes: s.Config.ServerMaxHeaderBytes}
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetHTTP2(true)
	p.SetUnencryptedHTTP2(true)
	server.Protocols = p
	go func() { _ = server.Serve(listener) }()
	return server, nil
}

package kernel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/coder/websocket"
	"github.com/pion/transport/v5/stdnet"
)

func TestFrawParentCancelClosesPendingWebSocket(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig := testXHTTPServerTLSConfig(t)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", tlsConfig)
	if err != nil {
		t.Fatal(err)
	}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "fraw", Port: 443}}
	value, err := newFrawAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*frawAdapter)
	defer a.Close()
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	if err := a.startOn(ctx, spec, AdapterHooks{DataPlane: flessLivePlane{}}, listener, network, allow, allow); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	cert, err := x509.ParseCertificate(tlsConfig.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(cert)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}
	defer transport.CloseIdleConnections()
	request, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	conn, response, err := websocket.Dial(request, "https://"+listener.Addr().String()+"/signal", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: transport}, Subprotocols: []string{"pandora-fraw-signal/1"},
	})
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	// 不发送问候，服务端正在等首帧；http.Server.Close 本身不会关劫持后的连接。
	cancel()
	closed := make(chan struct{})
	go func() { _ = a.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("取消入站后等待中的WSS处理者未退出")
	}
	if _, _, err := conn.Read(request); err == nil || request.Err() != nil {
		t.Fatalf("等待中WSS未主动断开：%v", err)
	}
	probe, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err == nil {
		_ = probe.Close()
		t.Fatal("取消入站后监听仍可连接")
	}
}

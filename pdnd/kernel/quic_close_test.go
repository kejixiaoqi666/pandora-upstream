package kernel

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/gofrs/uuid/v5"
	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
)

// 直接关服务，排除适配器异步取消恰巧先发关闭帧的情况。
func TestQUICCloseNotifiesIdleClient(t *testing.T) {
	cert, key := testXHTTPServerCertFiles(t)
	const id = "5d6f0a52-6ae1-4e8e-91b3-1f269c8f5c7a"
	for _, proto := range []string{"tuic", "hysteria2"} {
		t.Run(proto, func(t *testing.T) {
			port := reservePort(t)
			spec := InboundSpec{Config: core.InboundConfig{Protocol: proto, Listen: "127.0.0.1", Port: port, Raw: map[string]any{
				"cert_path": cert, "key_path": key, "network": "udp",
			}}}
			build := newTUICAdapter
			if proto == "hysteria2" {
				build = newHysteria2Adapter
			}
			a, err := build(spec)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if err := a.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if err := a.AddUsers([]core.User{{ID: 1, UUID: id}}); err != nil {
				t.Fatal(err)
			}
			c := dialQUICRetry(t, ctx, port, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h3"}}, &quic.Config{EnableDatagrams: true})
			defer func() { _ = c.CloseWithError(0, "") }()
			var service io.Closer
			switch v := a.(type) {
			case *tuicAdapter:
				service = v.service
				u := uuid.Must(uuid.FromString(id))
				state := c.ConnectionState()
				token, err := state.TLS.ExportKeyingMaterial(string(u[:]), []byte(id), 32)
				if err != nil {
					t.Fatal(err)
				}
				auth, err := c.OpenUniStreamSync(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := auth.Write(append(append([]byte{5, 0}, u[:]...), token...)); err != nil {
					t.Fatal(err)
				}
				_ = auth.Close()
				s, err := c.OpenStreamSync(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_ = s.SetDeadline(time.Now().Add(3 * time.Second))
				if _, err := s.Write([]byte{5, 1, 1, 127, 0, 0, 1, 0, 80, 'x'}); err != nil {
					t.Fatal(err)
				}
				var buf [1]byte
				if _, err := io.ReadFull(s, buf[:]); err != nil || buf[0] != 'x' {
					t.Fatalf("回显 %q: %v", buf, err)
				}
				_ = s.Close()
			case *hysteria2Adapter:
				service = v.service
				cc := (&http3.Transport{}).NewClientConn(c)
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://hysteria/auth", nil)
				req.Header.Set("Hysteria-Auth", id)
				req.Header.Set("Hysteria-CC-RX", "0")
				resp, err := cc.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != 233 {
					t.Fatal(resp.StatusCode)
				}
			}
			if err := service.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-c.Context().Done():
				var app *quic.ApplicationError
				if !errors.As(context.Cause(c.Context()), &app) || !app.Remote || app.ErrorCode != 0 {
					t.Fatal(context.Cause(c.Context()))
				}
			case <-time.After(2 * time.Second):
				t.Fatal("服务已关闭，客户端未收到 CONNECTION_CLOSE")
			}
		})
	}
}

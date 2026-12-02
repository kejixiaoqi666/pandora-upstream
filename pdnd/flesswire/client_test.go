package flesswire

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	anytls "github.com/aegispanel/nodeagent/internal/nativewire/anytls"
	"github.com/aegispanel/nodeagent/internal/nativewire/anytls/padding"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

type fixtureHandler struct {
	wg sync.WaitGroup
}

func (h *fixtureHandler) NewConnectionEx(_ context.Context, conn net.Conn, _, dest M.Socksaddr, _ N.CloseHandlerFunc) {
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer conn.Close()
		stream, err := AcceptStream(conn, dest.Port != 1)
		if err != nil {
			return
		}
		body, err := io.ReadAll(stream)
		if err == nil {
			_, _ = stream.Write(append([]byte("reply:"), body...))
			_ = stream.CloseWrite()
		}
	}()
}

func TestClientRealAnyTLSSession(t *testing.T) {
	for _, carrier := range []string{"direct", "ftps", "webdav"} {
		t.Run(carrier, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			handler := &fixtureHandler{}
			service, err := anytls.NewService(anytls.ServiceConfig{Users: []anytls.User{{Name: "fixture", Password: "fixture-password"}}, Handler: handler, Logger: logger.NOP(), PaddingScheme: padding.DefaultPaddingScheme})
			if err != nil {
				t.Fatal(err)
			}
			var workers sync.WaitGroup
			var sockets sync.Map
			defer func() {
				sockets.Range(func(key, _ any) bool { _ = key.(net.Conn).Close(); return true })
				workers.Wait()
				handler.wg.Wait()
			}()
			client, err := NewClient(ctx, ClientOptions{Password: "fixture-password", Carrier: carrier, Dial: func(_ context.Context) (net.Conn, error) {
				left, right := net.Pipe()
				sockets.Store(right, struct{}{})
				workers.Add(1)
				go func() {
					defer workers.Done()
					defer sockets.Delete(right)
					defer right.Close()
					conn, err := ServerCarrier(ctx, right, carrier)
					if err != nil {
						return
					}
					_ = service.NewConnection(ctx, conn, M.ParseSocksaddr("127.0.0.1:12345"), nil)
				}()
				return left, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			for _, port := range []uint16{443, 1, 443} {
				stream, err := client.DialTCP(ctx, M.ParseSocksaddrHostPort("target.example.test", port))
				if port == 1 {
					if err == nil {
						t.Fatal("目标拒绝被报告为成功")
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				_ = stream.SetDeadline(time.Now().Add(time.Second))
				if _, err := io.WriteString(stream, "upload"); err != nil {
					t.Fatal(err)
				}
				if err := stream.CloseWrite(); err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(stream)
				_ = stream.Close()
				if err != nil || string(got) != "reply:upload" {
					t.Fatalf("响应=%q err=%v", got, err)
				}
			}
			if err := client.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := client.DialTCP(ctx, M.ParseSocksaddr("target.example.test:443")); err == nil {
				t.Fatal("关闭后仍能拨号")
			}
		})
	}
}

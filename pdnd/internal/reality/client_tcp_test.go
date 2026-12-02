package reality

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// TCP 与 QUIC 共用认证实现，但 TCP 的关闭、截止和应用字节必须独立验证。
func TestNativeClientTCPHandoff(t *testing.T) {
	for _, invalid := range []string{"", "public-key", "short-id"} {
		t.Run("credential/"+invalid, func(t *testing.T) {
			key, err := ecdh.X25519().GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			shortID := [8]byte{1, 3, 5, 7}
			srv, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			done := make(chan error, 1)
			cfg := &Config{
				DialContext: (&net.Dialer{}).DialContext, Type: "tcp", Dest: mlkemTestTarget(t),
				ServerNames: map[string]bool{"reality.test": true}, PrivateKey: key.Bytes(),
				ShortIds: map[[8]byte]bool{shortID: true}, SessionTicketsDisabled: true,
			}
			go func() {
				raw, acceptErr := srv.Accept()
				if acceptErr != nil {
					done <- acceptErr
					return
				}
				defer raw.Close()
				_ = raw.SetDeadline(time.Now().Add(3 * time.Second))
				conn, handErr := ServerHandoff(t.Context(), raw, cfg)
				if handErr != nil {
					var rejected *RejectedError
					if errors.As(handErr, &rejected) {
						_ = rejected.Target.Close()
					}
					done <- handErr
					return
				}
				defer conn.Close()
				payload, readErr := io.ReadAll(io.LimitReader(conn, 1024))
				if readErr == nil {
					_, readErr = conn.Write(append([]byte("reply:"), payload...))
				}
				done <- readErr
			}()
			raw, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			clientCfg := &Config{ServerName: "reality.test", PublicKey: key.PublicKey().Bytes(),
				ShortId: shortID[:], MinVersion: VersionTLS13, CurvePreferences: []CurveID{X25519}}
			if invalid == "public-key" {
				other, keyErr := ecdh.X25519().GenerateKey(rand.Reader)
				if keyErr != nil {
					t.Fatal(keyErr)
				}
				clientCfg.PublicKey = other.PublicKey().Bytes()
			}
			if invalid == "short-id" {
				clientCfg.ShortId = []byte{2, 4, 6, 8}
			}
			client := Client(raw, clientCfg)
			defer client.Close()
			_ = client.SetDeadline(time.Now().Add(3 * time.Second))
			err = client.HandshakeContext(t.Context())
			if invalid != "" {
				if err == nil {
					t.Fatal("错误 REALITY 凭据被接受")
				}
				_ = raw.Close()
				if serverErr := <-done; serverErr == nil {
					t.Fatal("服务端接受错误凭据")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(client, "upload"); err != nil {
				t.Fatal(err)
			}
			if err := client.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(client)
			if err != nil || string(got) != "reply:upload" {
				t.Fatalf("半关闭后响应=%q err=%v", got, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNativeClientTCPHandshakeCancel(t *testing.T) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientRaw, silent := net.Pipe()
	defer silent.Close()
	client := Client(clientRaw, &Config{ServerName: "reality.test", PublicKey: key.PublicKey().Bytes(),
		MinVersion: VersionTLS13, CurvePreferences: []CurveID{X25519}})
	defer client.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- client.HandshakeContext(ctx) }()
	// 读到握手首字节后再取消，保证正在等待的是真实握手而不是未启动的 goroutine。
	_ = silent.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := silent.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消握手返回 %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("取消没有打断 TCP REALITY 握手")
	}
}

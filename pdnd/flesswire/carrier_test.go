package flesswire

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestCarriersPreserveBufferedSessionBytes(t *testing.T) {
	for _, carrier := range []string{"direct", "ftps", "webdav"} {
		t.Run(carrier, func(t *testing.T) {
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				conn, err := ServerCarrier(ctx, right, carrier)
				if err == nil {
					var got [7]byte
					_, err = io.ReadFull(conn, got[:])
					if err == nil && string(got[:]) != "session" {
						err = errors.New("会话字节被承载层吃掉")
					}
					if err == nil {
						_, err = conn.Write(got[:])
					}
				}
				done <- err
			}()
			conn, err := ClientCarrier(ctx, left, carrier)
			if err != nil {
				t.Fatal(err)
			}
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			if _, err := io.WriteString(conn, "session"); err != nil {
				t.Fatal(err)
			}
			var got [7]byte
			if _, err := io.ReadFull(conn, got[:]); err != nil || string(got[:]) != "session" {
				t.Fatalf("会话回显=%q err=%v", got, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCarrierRejectsUnknownBeforeIO(t *testing.T) {
	for _, handshake := range []func(context.Context, net.Conn, string) (net.Conn, error){ClientCarrier, ServerCarrier} {
		if _, err := handshake(t.Context(), nil, "unknown"); err == nil {
			t.Fatal("未知承载未被拒绝")
		}
	}
}

func TestCarrierCancellation(t *testing.T) {
	for _, carrier := range []string{"ftps", "webdav"} {
		t.Run(carrier, func(t *testing.T) {
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { _, err := ClientCarrier(ctx, left, carrier); done <- err }()
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("取消返回 %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("承载握手不响应取消")
			}
		})
	}
}

func TestFTPSRejectsOversizedLine(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := ServerCarrier(ctx, right, "ftps"); done <- err }()
	if _, err := bufio.NewReader(left).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.WriteString(left, strings.Repeat("X", 8192)+"\r\n") }()
	if err := <-done; err == nil {
		t.Fatal("超长 FTP 行被接受")
	}
}

func TestWebDAV207IsNotTunnelSuccess(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	go func() {
		reader := bufio.NewReader(right)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if line == "\r\n" {
				_, _ = io.WriteString(right, "HTTP/1.1 207 Multi-Status\r\nContent-Length: 0\r\n\r\n")
				return
			}
		}
	}()
	if _, err := ClientCarrier(ctx, left, "webdav"); err == nil {
		t.Fatal("207 被当作隧道升级成功")
	}
}

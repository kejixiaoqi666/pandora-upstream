package flesswire

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestConfirmedStreamHalfClose(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	_ = left.SetDeadline(time.Now().Add(2 * time.Second))
	_ = right.SetDeadline(time.Now().Add(2 * time.Second))
	done := make(chan error, 1)
	go func() {
		conn, err := AcceptStream(right, true)
		if err == nil {
			payload, readErr := io.ReadAll(conn)
			if readErr != nil {
				err = readErr
			} else {
				_, err = conn.Write(append([]byte("reply:"), payload...))
				if err == nil {
					err = conn.CloseWrite()
				}
			}
		}
		done <- err
	}()
	conn, err := ConfirmStream(t.Context(), left)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("fixture"), 10000)
	if n, err := conn.Write(payload); err != nil || n != len(payload) {
		t.Fatalf("写入=%d %v", n, err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("late")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("FIN 后写入=%v", err)
	}
	got, err := io.ReadAll(conn)
	if err != nil || !bytes.Equal(got, append([]byte("reply:"), payload...)) {
		t.Fatalf("FIN 后响应长度=%d err=%v", len(got), err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestConfirmedStreamRejectAndCancel(t *testing.T) {
	t.Run("reject", func(t *testing.T) {
		left, right := net.Pipe()
		defer left.Close()
		defer right.Close()
		go func() { _, _ = AcceptStream(right, false) }()
		if _, err := ConfirmStream(t.Context(), left); !errors.Is(err, ErrTargetRefused) {
			t.Fatalf("目标拒绝=%v", err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		left, right := net.Pipe()
		defer left.Close()
		defer right.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := ConfirmStream(ctx, left); !errors.Is(err, context.Canceled) {
			t.Fatalf("取消=%v", err)
		}
	})
}

func TestStreamRejectsMalformedFrames(t *testing.T) {
	for _, wire := range [][]byte{{9, 0, 0}, {0, 0, 1, 1}, {1, 0, 0}, {1, 0x40, 1}, {1, 0, 2, 1}} {
		left, right := net.Pipe()
		go func() {
			defer right.Close()
			_, _ = right.Write([]byte{1, 0})
			_, _ = right.Write(wire)
		}()
		conn, err := ConfirmStream(t.Context(), left)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(conn); err == nil {
			t.Fatalf("错误帧被接受：%x", wire)
		}
		_ = left.Close()
	}
}

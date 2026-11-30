package flesswire

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 不在数据边界暂停目标；迁移必须等待正在消费的旧帧并续接同一逻辑流。
func TestAsymmetricMigrationDuringContinuousDuplex(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	claims := fixtureDirectionClaims()
	var starts atomic.Int32
	server, err := NewAsymmetricServer(ctx, AsymmetricServerOptions{Scope: claims.Scope,
		Lookup: func(id int64) (string, bool) { return "public-direction-fixture", id == claims.UserID },
		Handle: func(_ context.Context, _ int64, conn net.Conn) {
			starts.Add(1)
			if _, err := io.Copy(conn, conn); err == nil {
				_ = conn.(interface{ CloseWrite() error }).CloseWrite()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var serving sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			serving.Add(1)
			go func() { defer serving.Done(); _ = server.ServePath(ctx, conn) }()
		}
	}()
	defer func() { _ = listener.Close(); <-acceptDone; _ = server.Close(); serving.Wait() }()
	client, err := DialAsymmetric(ctx, ctx, AsymmetricClientOptions{Scope: claims.Scope, UserID: claims.UserID,
		Password: "public-direction-fixture", Dial: func(ctx context.Context, _ byte) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	payload := make([]byte, 4<<20)
	for i := 0; i < len(payload); i += 8 {
		binary.BigEndian.PutUint64(payload[i:], uint64(i))
	}
	writeDone := make(chan error, 1)
	go func() {
		_, err := client.Write(payload)
		if err == nil {
			err = client.CloseWrite()
		}
		writeDone <- err
	}()
	readStarted := make(chan struct{})
	readDone := make(chan error, 1)
	go func() {
		var got bytes.Buffer
		b := make([]byte, 997)
		announced := false
		for got.Len() < len(payload) {
			n, err := client.Read(b)
			if n > 0 {
				_, _ = got.Write(b[:n])
			}
			if !announced && got.Len() >= 997 {
				close(readStarted)
				announced = true
			}
			if err != nil {
				readDone <- err
				return
			}
		}
		if !bytes.Equal(got.Bytes(), payload) {
			readDone <- io.ErrUnexpectedEOF
			return
		}
		readDone <- nil
	}()
	select {
	case <-readStarted:
	case <-ctx.Done():
		t.Fatal("连续传输未开始")
	}
	for range 8 {
		if err := client.MigrateDownlink(ctx); err != nil {
			t.Fatal("持续传输期间迁移失败：", err)
		}
	}
	for _, done := range []chan error{writeDone, readDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("持续传输没有收尾")
		}
	}
	if starts.Load() != 1 {
		t.Fatalf("内层重复启动%d次", starts.Load())
	}
}

package flesswire

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func directionTCPPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	server, err := listener.Accept()
	if err != nil {
		_ = client.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	return client, server
}

// 仅验逻辑流真实TCP断路，不代表REALITY、票据准入或NativeCore已接上非对称。
func TestDirectionStreamTCPMigrationKeepsTarget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	upClient, upServer := directionTCPPair(t)
	client := newDirectionStream(ctx, upClient, false, nil)
	server := newDirectionStream(ctx, upServer, true, newDirectionBudget())
	defer client.Close()
	defer server.Close()
	left, right := directionTCPPair(t)
	if err := client.attachDownlink(left, 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := server.attachDownlink(right, 1, 0); err != nil {
		t.Fatal(err)
	}

	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	var accepted atomic.Int32
	continueTarget := make(chan struct{})
	defer close(continueTarget)
	payload := make([]byte, 2<<20)
	for offset := 0; offset < len(payload); offset += 8 {
		binary.BigEndian.PutUint64(payload[offset:], uint64(offset))
	}
	targetDone := make(chan error, 1)
	go func() {
		conn, err := target.Accept()
		if err != nil {
			targetDone <- err
			return
		}
		accepted.Add(1)
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
		var request [7]byte
		if _, err = io.ReadFull(conn, request[:]); err == nil && string(request[:]) != "request" {
			err = io.ErrUnexpectedEOF
		}
		if err == nil {
			_, err = conn.Write(payload[:65536])
		}
		if err == nil {
			select {
			case <-continueTarget:
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		if err == nil {
			_, err = conn.Write(payload[65536:])
		}
		if err == nil {
			err = conn.(*net.TCPConn).CloseWrite()
		}
		if err == nil {
			_, err = io.Copy(io.Discard, conn)
		}
		targetDone <- err
	}()
	upstream, err := (&net.Dialer{}).DialContext(ctx, "tcp", target.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	relayDone := make(chan struct{})
	go func() { core.Relay(server, upstream, core.RelayOptions{}); close(relayDone) }()
	if _, err := client.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(client, got[:65536]); err != nil {
		t.Fatal(err)
	}
	// 切断下行但保持上行和同一个target，等待旧帧消费位置成为可恢复边界。
	_ = left.Close()
	deadline := time.Now().Add(time.Second)
	for client.receiver.position() != 65536 {
		if time.Now().After(deadline) {
			t.Fatal("接收位置未提交")
		}
		time.Sleep(time.Millisecond)
	}
	nextClient, nextServer := directionTCPPair(t)
	if err := client.attachDownlink(nextClient, 2, 65536); err != nil {
		t.Fatal(err)
	}
	if err := server.attachDownlink(nextServer, 2, 65536); err != nil {
		t.Fatal(err)
	}
	continueTarget <- struct{}{}
	if _, err := io.ReadFull(client, got[65536:]); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("迁移后有丢失、重复或乱序")
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-targetDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("目标连接未收尾")
	}
	select {
	case <-relayDone:
	case <-ctx.Done():
		t.Fatal("Relay未收尾")
	}
	if accepted.Load() != 1 {
		t.Fatal("迁移重建了目标连接")
	}
}

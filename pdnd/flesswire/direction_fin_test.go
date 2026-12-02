package flesswire

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestDirectionStreamRelayPreservesQueuedReplyAfterRequestFIN(t *testing.T) {
	client, server := directionStreamFixture(t)
	upstream, target := directionTCPPair(t)
	defer target.Close()
	payload := bytes.Repeat([]byte("response-fixture"), 10000)
	done := make(chan struct{})
	go func() {
		core.Relay(server, upstream, core.RelayOptions{})
		_ = server.Close()
		close(done)
	}()
	targetDone := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(target)
		if err == nil {
			_, err = target.Write(payload)
		}
		_ = target.Close()
		targetDone <- err
	}()
	if _, err := client.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	// 让Relay先读完目标响应并进入CloseWrite，客户端稍后才开始消费下行。
	time.Sleep(50 * time.Millisecond)
	got, err := io.ReadAll(client)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("FIN后响应=%d want=%d err=%v", len(got), len(payload), err)
	}
	if err := <-targetDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Relay未收尾")
	}
}

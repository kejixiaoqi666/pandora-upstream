package hy3client

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// 底层被背压卡住时，关联取消只能取消自己的提交，不能关其它关联的 QUIC。
func TestDatagramSenderCancelAndBound(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	sender := newDatagramSender(func([]byte) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	})
	defer func() { close(release); sender.Close() }()
	firstDone := make(chan struct{})
	if err := sender.Send(context.Background(), firstDone, []byte("blocked")); err != nil {
		t.Fatal(err)
	}
	<-entered
	stale := make(chan struct{})
	if err := sender.Send(context.Background(), stale, []byte("stale")); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < datagramSendQueue; i++ {
		if err := sender.Send(context.Background(), firstDone, []byte("queued")); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := sender.Send(ctx, firstDone, []byte("excess")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("满队列未尊重取消", err)
	}
	closed := make(chan struct{})
	close(closed)
	if err := sender.Send(context.Background(), closed, []byte("closed")); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	close(stale)
	waiting := make(chan struct{})
	result := make(chan error, 1)
	go func() { result <- sender.Send(context.Background(), waiting, []byte("cancel me")) }()
	close(waiting)
	select {
	case err := <-result:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("关联取消未打断满队列等待")
	}
}

func TestDatagramSenderSkipsCancelledAssociation(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	sender := newDatagramSender(func([]byte) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	})
	live := make(chan struct{})
	stale := make(chan struct{})
	if err := sender.Send(context.Background(), live, []byte("first")); err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := sender.Send(context.Background(), stale, []byte("stale")); err != nil {
		t.Fatal(err)
	}
	close(stale)
	close(release)
	sender.Close()
	if calls.Load() != 1 {
		t.Fatalf("关闭/取消后仍发出排队数据: %d", calls.Load())
	}
}

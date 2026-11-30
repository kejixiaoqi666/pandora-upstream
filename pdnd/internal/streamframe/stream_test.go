package streamframe

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net"
	"testing"
	"time"
)

func TestStreamGoldenWire(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	_ = left.SetDeadline(time.Now().Add(time.Second))
	_ = right.SetDeadline(time.Now().Add(time.Second))
	done := make(chan error, 1)
	go func() {
		stream, err := Accept(right, true)
		if err == nil {
			_, err = stream.Write([]byte("ABC"))
		}
		if err == nil {
			err = stream.CloseWrite()
		}
		done <- err
	}()
	// 独立字节期望：确认01 00，数据01 0003 ABC，方向FIN 00 0000。
	want, err := hex.DecodeString("0100010003414243000000")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(want))
	if _, err := io.ReadFull(left, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("wire=%x want=%x", got, want)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestStreamReadsGoldenWire(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	go func() {
		wire, _ := hex.DecodeString("0100010003414243000000")
		for _, b := range wire {
			_, _ = right.Write([]byte{b})
		}
	}()
	stream, err := Confirm(ctx, left)
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.SetReadDeadline(time.Now().Add(time.Second))
	got, err := io.ReadAll(stream)
	if err != nil || string(got) != "ABC" {
		t.Fatalf("读取=%q err=%v", got, err)
	}
}

// writeCounter 记录底层 Write 的次数：承载是按消息收发的通道时，次数就是消息条数。
type writeCounter struct {
	net.Conn
	writes int
}

func (c *writeCounter) Write(p []byte) (int, error) {
	c.writes++
	return len(p), nil
}

func TestStreamWriteIsOneUnderlyingWritePerFrame(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	counter := &writeCounter{Conn: left}
	stream := &Stream{Conn: counter}
	if _, err := stream.Write(make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	if counter.writes != 1 {
		t.Fatalf("单帧底层写 %d 次，应为 1 次", counter.writes)
	}
	counter.writes = 0
	if _, err := stream.Write(make([]byte, maxPayload*2+1)); err != nil {
		t.Fatal(err)
	}
	if counter.writes != 3 {
		t.Fatalf("三帧底层写 %d 次，应为 3 次", counter.writes)
	}
}

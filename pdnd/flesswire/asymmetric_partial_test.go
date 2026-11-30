package flesswire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func TestDirectionStreamPartialFrameReplaysFromConsumedOffset(t *testing.T) {
	payload := []byte("partial-frame-public-fixture")
	var encoded bytes.Buffer
	if err := writeDirectionFrame(&encoded, directionFrame{kind: directionData, payload: payload}); err != nil {
		t.Fatal(err)
	}
	for cut := 1; cut < encoded.Len(); cut++ {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			up, peer := net.Pipe()
			defer peer.Close()
			client := newDirectionStream(ctx, up, false, nil)
			defer client.Close()
			left, right := net.Pipe()
			defer right.Close()
			if err := client.attachDownlink(left, 1, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := right.Write(encoded.Bytes()[:cut]); err != nil {
				t.Fatal(err)
			}
			_ = right.Close()
			if err := client.waitDownlink(ctx); err != nil {
				t.Fatal(err)
			}
			if client.ctx.Err() != nil || client.receiver.position() != 0 {
				t.Fatal("不完整帧关闭会话或推进了消费位置")
			}
			next, remote := net.Pipe()
			defer remote.Close()
			if err := client.attachDownlink(next, 2, 0); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				err := writeDirectionFrame(remote, directionFrame{kind: directionData, payload: payload})
				if err == nil {
					var ack directionFrame
					ack, err = readDirectionFrame(remote)
					if err == nil && (ack.kind != directionACK || ack.offset != uint64(len(payload))) {
						err = errDirectionTicket
					}
				}
				if err == nil {
					err = writeDirectionFrame(remote, directionFrame{kind: directionFIN, offset: uint64(len(payload))})
				}
				if err == nil {
					var ack directionFrame
					ack, err = readDirectionFrame(remote)
					if err == nil && (ack.kind != directionFINACK || ack.offset != uint64(len(payload))) {
						err = errDirectionTicket
					}
				}
				done <- err
			}()
			got, err := io.ReadAll(client)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("半帧恢复字节=%q，错误=%v", got, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAsymmetricMigrationBlockedConsumerCancellation(t *testing.T) {
	up, peer := net.Pipe()
	defer peer.Close()
	client := &AsymmetricConn{directionStream: newDirectionStream(t.Context(), up, false, nil), migrateGate: make(chan struct{}, 1)}
	defer client.Close()
	left, right := net.Pipe()
	defer right.Close()
	if err := client.attachDownlink(left, 1, 0); err != nil {
		t.Fatal(err)
	}
	// 物理帧已读全，但没有逻辑读者，消费位置必须仍为0；关闭socket不能越过此消费任务。
	if err := writeDirectionFrame(right, directionFrame{kind: directionData, payload: []byte("blocked-reader")}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := client.MigrateDownlink(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等待旧消费者取消=%v", err)
	}
	if client.ctx.Err() == nil || client.receiver.position() != 0 {
		t.Fatal("迁移超时未结束会话或提前确认了未消费字节")
	}
	if _, err := client.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("取消后的逻辑读取=%v", err)
	}
}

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

func TestDirectionHandshakePreservesFirstFrame(t *testing.T) {
	c := fixtureDirectionClaims()
	now := time.Unix(c.IssuedAt, 0)
	ticket := ownerTicket(t, c, now)
	left, right := directionTCPPair(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := acceptDirection(ctx, right, func(got []byte, offset uint64) error {
			if !bytes.Equal(got, ticket) || offset != 17 {
				return errDirectionTicket
			}
			return nil
		})
		if err == nil {
			err = writeDirectionFrame(right, directionFrame{kind: directionData, offset: 17, payload: []byte("ABC")})
		}
		done <- err
	}()
	if err := connectDirection(ctx, left, ticket, 17); err != nil {
		t.Fatal(err)
	}
	frame, err := readDirectionFrame(left)
	if err != nil || frame.offset != 17 || string(frame.payload) != "ABC" {
		t.Fatal("确认吃掉了数据帧：", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDirectionHandshakeRejectAndCancel(t *testing.T) {
	for _, mode := range []string{"reject", "cancel_client", "cancel_server"} {
		t.Run(mode, func(t *testing.T) {
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := fixtureDirectionClaims()
			ticket := ownerTicket(t, c, time.Unix(c.IssuedAt, 0))
			if mode == "reject" {
				done := make(chan error, 1)
				go func() { done <- acceptDirection(ctx, right, func([]byte, uint64) error { return errDirectionTicket }) }()
				if err := connectDirection(ctx, left, ticket, 0); !errors.Is(err, errDirectionTicket) {
					t.Fatalf("拒绝=%v", err)
				}
				if err := <-done; !errors.Is(err, errDirectionTicket) {
					t.Fatal(err)
				}
				return
			}
			done := make(chan error, 1)
			if mode == "cancel_client" {
				go func() { done <- connectDirection(ctx, left, ticket, 0) }()
			} else {
				go func() {
					done <- acceptDirection(ctx, right, func([]byte, uint64) error { t.Error("未收票据就调用准入"); return nil })
				}()
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("取消=%v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("取消未打断方向握手")
			}
		})
	}
}

func TestDirectionHandshakeRejectsTruncatedTicket(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	done := make(chan error, 1)
	go func() { _, _ = left.Write([]byte{1, DirectionUp}); _ = left.Close() }()
	go func() {
		done <- acceptDirection(t.Context(), right, func([]byte, uint64) error { t.Error("短票据触发准入"); return nil })
	}()
	if err := <-done; err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("短票据拒绝=%v", err)
	}
}

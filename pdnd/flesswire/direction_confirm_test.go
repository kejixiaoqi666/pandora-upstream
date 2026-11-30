package flesswire

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func TestDirectionConfirmationWaitsForBothHandshakes(t *testing.T) {
	for _, first := range []byte{DirectionUp, DirectionDown} {
		t.Run(map[byte]string{DirectionUp: "up_first", DirectionDown: "down_first"}[first], func(t *testing.T) {
			o, c, now := ownerFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			upClient, upRaw := ownerPipe(t)
			downClient, downRaw := ownerPipe(t)
			up, down := newDirectionGate(upRaw), newDirectionGate(downRaw)
			up.activate()
			down.activate()
			var pair *directionPair
			var server *directionStream
			starts := 0
			start := func(conn net.Conn) *directionStream {
				starts++
				return newDirectionStream(ctx, conn, true, newDirectionBudget())
			}
			for _, direction := range []byte{first, 3 - first} {
				c.Direction, c.Nonce[0] = direction, direction
				gate := down
				if direction == DirectionUp {
					gate = up
				}
				var err error
				pair, err = o.admit(ownerTicket(t, c, now), "public-direction-fixture", direction, gate, now)
				if err != nil {
					t.Fatal(err)
				}
				logical, fresh, err := o.confirm(pair, c, gate, 0, start)
				if err != nil {
					t.Fatal(err)
				}
				if direction == first && (logical != nil || fresh || starts != 0) {
					t.Fatal("单方向确认就启动了内层")
				}
				server = logical
			}
			if starts != 1 || server == nil {
				t.Fatal("双方向确认没有且仅有一次启动")
			}
			client := newDirectionStream(ctx, upClient, false, nil)
			defer client.Close()
			if err := client.attachDownlink(downClient, 1, 0); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := server.Write([]byte("paired")); done <- err }()
			var b [6]byte
			if _, err := io.ReadFull(client, b[:]); err != nil || string(b[:]) != "paired" {
				t.Fatal("配对未交付数据：", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			o.revoke(c.UserID)
			select {
			case <-server.ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("撤销没有关闭逻辑流")
			}
			if server.window.budget.used != 0 {
				t.Fatal("撤销未释放回放预算")
			}
		})
	}
}

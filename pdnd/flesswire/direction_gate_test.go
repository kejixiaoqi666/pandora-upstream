package flesswire

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func TestDirectionGateBlocksUntilConfirmation(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	gate := newDirectionGate(left)
	defer gate.Close()
	done := make(chan error, 1)
	go func() { _, err := gate.Write([]byte("data")); done <- err }()
	_ = right.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if _, err := right.Read(make([]byte, 4)); err == nil {
		t.Fatal("确认之前写入了逻辑数据")
	}
	_ = right.SetReadDeadline(time.Now().Add(time.Second))
	gate.activate()
	var got [4]byte
	if _, err := io.ReadFull(right, got[:]); err != nil || string(got[:]) != "data" {
		t.Fatal("确认之后未交付数据：", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestOwnedDirectionSuccessAndReject(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(map[bool]string{true: "valid", false: "revoked"}[valid], func(t *testing.T) {
			claims := fixtureDirectionClaims()
			claims.Direction, claims.Generation = DirectionUp, 1
			claims.IssuedAt, claims.ExpiresAt = time.Now().Unix(), time.Now().Unix()+30
			owner, err := newDirectionOwner(claims.Scope)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.close()
			left, right := directionTCPPair(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				pair, got, gate, err := acceptOwnedDirection(ctx, owner, right, func(id int64) (string, bool) {
					return "public-direction-fixture", valid && id == claims.UserID
				}, nil)
				if err == nil {
					if got != claims || pair == nil {
						t.Error("准入身份发生改变")
					}
					_, err = gate.Write([]byte("data"))
				}
				done <- err
			}()
			err = connectDirection(ctx, left, ownerTicket(t, claims, time.Now()), 0)
			if !valid {
				if err == nil {
					t.Fatal("撤销用户仍可准入")
				}
				if err := <-done; err == nil {
					t.Fatal("服务端接受撤销用户")
				}
				if len(owner.sessions) != 0 {
					t.Fatal("失败准入占用了方向")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got [4]byte
			if _, err := io.ReadFull(left, got[:]); err != nil || string(got[:]) != "data" {
				t.Fatal("首帧丢失：", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOwnedDirectionFailedConfirmationRemovesReservation(t *testing.T) {
	claims := fixtureDirectionClaims()
	claims.Generation = 1
	claims.IssuedAt, claims.ExpiresAt = time.Now().Unix(), time.Now().Unix()+30
	owner, err := newDirectionOwner(claims.Scope)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.close()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reserved := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, _, _, err := acceptOwnedDirection(ctx, owner, right, func(int64) (string, bool) { return "public-direction-fixture", true },
			func(*directionPair, DirectionClaims, uint64) error { close(reserved); return nil })
		done <- err
	}()
	wire := ownerTicket(t, claims, time.Now())
	var offset [8]byte
	binary.BigEndian.PutUint64(offset[:], 0)
	if _, err := left.Write(append(wire, offset[:]...)); err != nil {
		t.Fatal(err)
	}
	<-reserved
	// 不读确认，令服务端卡在响应写，取消必须撤掉刚提交的会话。
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("确认失败仍成功")
		}
	case <-time.After(time.Second):
		t.Fatal("握手取消未收尾")
	}
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if len(owner.sessions) != 0 || len(owner.perUser) != 0 || len(owner.retired) != 1 {
		t.Fatal("失败确认遗留方向或未记录会话结束")
	}
}

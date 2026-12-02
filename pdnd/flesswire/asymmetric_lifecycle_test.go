package flesswire

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestAsymmetricServerLostDownlinkExpiresWithoutTraffic(t *testing.T) {
	claims := fixtureDirectionClaims()
	claims.Generation = 1
	claims.IssuedAt = time.Now().Unix()
	claims.ExpiresAt = claims.IssuedAt + 30
	started := make(chan net.Conn, 1)
	finished := make(chan struct{})
	s, err := NewAsymmetricServer(t.Context(), AsymmetricServerOptions{
		Scope:  claims.Scope,
		Lookup: func(id int64) (string, bool) { return "public-direction-fixture", id == claims.UserID },
		Handle: func(ctx context.Context, _ int64, conn net.Conn) {
			started <- conn
			<-ctx.Done()
			close(finished)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	claims.Direction, claims.Nonce[0] = DirectionUp, 1
	up := connectAsymmetricFixture(t, s, claims, 0)
	defer up.Close()
	claims.Direction, claims.Nonce[0] = DirectionDown, 2
	down := connectAsymmetricFixture(t, s, claims, 0)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("逻辑处理者未启动")
	}
	_ = down.Close()
	key := directionSessionKey{claims.UserID, claims.SessionID}
	deadline := time.Now().Add(time.Second)
	var detached time.Time
	for {
		s.owner.mu.Lock()
		pair := s.owner.sessions[key]
		if pair != nil && pair.down == nil {
			detached = pair.detached
		}
		s.owner.mu.Unlock()
		if !detached.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("无流量时下行断开没有进入恢复窗口")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-finished:
		t.Fatal("下行断开立即杀死了可恢复逻辑流")
	default:
	}
	// 使用同一生产sweep推进时间，不修改全局时钟或等待真实30秒。
	s.owner.sweep(detached.Add(30 * time.Second))
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("恢复窗口过期未终止处理者")
	}
	assertDirectionClosed(t, up)
	s.owner.mu.Lock()
	live := len(s.owner.sessions)
	s.owner.mu.Unlock()
	if live != 0 {
		t.Fatal("恢复窗口结束后仍保留活动会话")
	}
}

package flesswire

import (
	"context"
	"errors"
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

// 服务端某一代下行准入后还没收尾（应答没写完、没 confirm），新一代就已准入：旧代的收尾失败只关它自己，
// 不能结束会话，新代要能接上逻辑流（CI 上 TestAsymmetricMigrationDuringContinuousDuplex 连续迁移时偶发撞上）。
func TestAsymmetricServerSupersededDownlinkKeepsSession(t *testing.T) {
	claims := fixtureDirectionClaims()
	claims.Generation = 1
	claims.IssuedAt = time.Now().Unix()
	claims.ExpiresAt = claims.IssuedAt + 30
	started := make(chan struct{})
	finished := make(chan struct{})
	s, err := NewAsymmetricServer(t.Context(), AsymmetricServerOptions{
		Scope:  claims.Scope,
		Lookup: func(id int64) (string, bool) { return "public-direction-fixture", id == claims.UserID },
		Handle: func(ctx context.Context, _ int64, _ net.Conn) {
			close(started)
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
	down1 := connectAsymmetricFixture(t, s, claims, 0)
	defer down1.Close()
	<-started

	// 第 2 代走 net.Pipe：服务端准入后写准入应答会一直等读者，停在收尾之前。
	left, right := net.Pipe()
	defer left.Close()
	served := make(chan error, 1)
	go func() { served <- s.ServePath(t.Context(), right) }()
	claims.Generation, claims.Nonce[0] = 2, 3
	request := append(ownerTicket(t, claims, time.Now()), make([]byte, 8)...)
	if _, err := left.Write(request); err != nil {
		t.Fatal(err)
	}
	key := directionSessionKey{claims.UserID, claims.SessionID}
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.owner.mu.Lock()
		generation := s.owner.sessions[key].generation
		s.owner.mu.Unlock()
		if generation == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("第 2 代没有准入")
		}
		time.Sleep(time.Millisecond)
	}

	// 第 3 代准入时替换并关掉第 2 代，第 2 代的收尾随之失败。
	claims.Generation, claims.Nonce[0] = 3, 4
	down3 := connectAsymmetricFixture(t, s, claims, 0)
	defer down3.Close()
	// 被替换是正常结局：返回 net.ErrClosed，kernel 上报连接失败时跳过它（TestReportAdapterConnErrorSkipsNormalEndings），
	// 不在正常用户的来源上记 protocol_garbage、不打 WARN。
	if err := <-served; !errors.Is(err, net.ErrClosed) {
		t.Fatalf("被替换的第 2 代应以 net.ErrClosed 结束，实际 %v", err)
	}
	select {
	case <-finished:
		t.Fatal("被替换的旧代收尾失败结束了整个会话")
	case <-time.After(100 * time.Millisecond):
	}
	s.owner.mu.Lock()
	pair := s.owner.sessions[key]
	s.owner.mu.Unlock()
	if pair == nil || pair.generation != 3 || pair.logical.generation != 3 {
		t.Fatalf("会话应在第 3 代上续接：%+v", pair)
	}
}

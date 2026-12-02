package frawwire

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestPresharedSetupBeforeHandshake(t *testing.T) {
	users := &presharedUsers{password: "public-setup-fixture"}
	r, opts := registryFixture(t, users)
	session := strings.Repeat("02", 16)
	if _, err := r.Prepare(t.Context(), "public-user-fixture", session, "controlled", time.Minute, opts); err != nil {
		t.Fatal(err)
	}
	remote, err := PreparePreshared(t.Context(), PresharedOptions{
		PeerOptions: opts, Scope: strings.Repeat("01", 16), Session: session,
		User: "public-user-fixture", Role: "controlling", Password: users.password, Lifetime: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	refused := errors.New("宿主登记拒绝")
	called := false
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = r.StartWithSetup(ctx, "public-user-fixture", session, remote.Description(), func(context.Context, net.Conn) {}, func(peer *Peer) error {
		called = true
		select {
		case <-peer.connected:
			t.Error("登记回调晚于握手")
		default:
		}
		return refused
	})
	if !called || !errors.Is(err, refused) || ctx.Err() != nil {
		t.Fatalf("宿主未在握手前拒绝: called=%v err=%v", called, err)
	}
	if _, err := r.Start(ctx, "public-user-fixture", session, remote.Description()); err == nil {
		t.Fatal("登记失败后重新消费描述")
	}
}

func TestPresharedHandlerCannotRebind(t *testing.T) {
	p := preparePresharedFixture(t, "controlled", time.Minute, nil)
	if err := p.bindHandler(func(context.Context, net.Conn) {}); err != nil {
		t.Fatal(err)
	}
	if err := p.bindHandler(func(context.Context, net.Conn) {}); err == nil {
		t.Fatal("处理器允许重复绑定")
	}
	p.mu.Lock()
	p.started = true
	p.mu.Unlock()
	if err := p.bindHandler(func(context.Context, net.Conn) {}); err == nil {
		t.Fatal("启动后允许绑定处理器")
	}
}

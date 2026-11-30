package frawwire

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPresharedRegistryConcurrentPrepareOnlyOne(t *testing.T) {
	users := &presharedUsers{password: "public-preshared-password"}
	r, opts := registryFixture(t, users)
	const count = 8
	done := make(chan error, count)
	for range count {
		go func() {
			_, err := r.Prepare(t.Context(), "public-user-fixture", strings.Repeat("02", 16), "controlled", time.Minute, opts)
			done <- err
		}()
	}
	successes := 0
	for range count {
		if err := <-done; err == nil {
			successes++
		}
	}
	r.mu.Lock()
	active, records := r.active, len(r.entries)
	r.mu.Unlock()
	if successes != 1 || active != 1 || records != 1 {
		t.Fatalf("并发准备成功/活动/记录=%d/%d/%d", successes, active, records)
	}
}

func TestPresharedRegistryRetiredEntryKeepsOnlyReplayMarker(t *testing.T) {
	users := &presharedUsers{password: "public-preshared-password"}
	r, opts := registryFixture(t, users)
	session := strings.Repeat("02", 16)
	if _, err := r.Prepare(t.Context(), "public-user-fixture", session, "controlled", time.Minute, opts); err != nil {
		t.Fatal(err)
	}
	r.Revoke("public-user-fixture")
	r.mu.Lock()
	entry := r.entries[session]
	retained := entry != nil && (entry.peer != nil || entry.cancel != nil || entry.credential != [32]byte{})
	active := r.active
	r.mu.Unlock()
	if entry == nil || retained || active != 0 {
		t.Fatal("撤销后的结束记录仍引用Peer、上下文或凭据摘要，或丢失防重放记号")
	}
	_ = r.Close()
	r.mu.Lock()
	records := len(r.entries)
	r.mu.Unlock()
	if records != 0 {
		t.Fatal("准备表关闭后仍保留结束记录")
	}
}

func TestPresharedRegistryExpiryReleasesAndForgets(t *testing.T) {
	users := &presharedUsers{password: "public-preshared-password"}
	r, opts := registryFixture(t, users)
	session := strings.Repeat("02", 16)
	if _, err := r.Prepare(t.Context(), "public-user-fixture", session, "controlled", time.Second, opts); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	peer := r.entries[session].peer
	r.mu.Unlock()
	select {
	case <-peer.Peer().Done():
	case <-time.After(2 * time.Second):
		t.Fatal("准备表的到期对象没有关闭")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		r.mu.Lock()
		r.sweepLocked(time.Now())
		active, records, perUser := r.active, len(r.entries), len(r.perUser)
		r.mu.Unlock()
		if active == 0 && records == 0 && perUser == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("到期后仍保留活动/记录/用户=%d/%d/%d", active, records, perUser)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPresharedRegistryCloseInterruptsStarting(t *testing.T) {
	users := &presharedUsers{password: "public-preshared-password"}
	r, opts := registryFixture(t, users)
	remote, remoteOpts := registryFixture(t, users)
	session := strings.Repeat("02", 16)
	if _, err := r.Prepare(t.Context(), "public-user-fixture", session, "controlling", time.Minute, opts); err != nil {
		t.Fatal(err)
	}
	wire, err := remote.Prepare(t.Context(), "public-user-fixture", session, "controlled", time.Minute, remoteOpts)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.Start(t.Context(), "public-user-fixture", session, wire)
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		r.mu.Lock()
		used := r.entries[session].used
		r.mu.Unlock()
		if used {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("准备表没有消费启动资格")
		}
		time.Sleep(time.Millisecond)
	}
	closed := make(chan struct{})
	go func() { _ = r.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("准备表关闭未打断建链")
	}
	if err := <-done; err == nil {
		t.Fatal("准备表关闭后仍发布Peer")
	}
	if _, err := r.Prepare(context.Background(), "public-user-fixture", strings.Repeat("03", 16), "controlled", time.Minute, opts); err == nil {
		t.Fatal("关闭后仍接受准备")
	}
}

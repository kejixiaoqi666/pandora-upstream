package frawwire

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/transport/v5/stdnet"
)

type presharedUsers struct {
	mu       sync.Mutex
	password string
}

func (u *presharedUsers) lookup(user string) (string, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.password, user == "public-user-fixture" && u.password != ""
}

func registryFixture(t *testing.T, users *presharedUsers) (*PresharedRegistry, PeerOptions) {
	t.Helper()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	r, err := NewPresharedRegistry(t.Context(), strings.Repeat("01", 16), users.lookup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r, PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow}
}

func TestPresharedRegistryPairAndRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	users := &presharedUsers{password: "public-preshared-password"}
	left, leftOpts := registryFixture(t, users)
	right, rightOpts := registryFixture(t, users)
	rightOpts.Handle = func(_ context.Context, conn net.Conn) { _, _ = io.Copy(conn, conn) }
	const user = "public-user-fixture"
	session := strings.Repeat("02", 16)
	leftWire, err := left.Prepare(ctx, user, session, "controlling", time.Minute, leftOpts)
	if err != nil {
		t.Fatal(err)
	}
	rightWire, err := right.Prepare(ctx, user, session, "controlled", time.Minute, rightOpts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := left.Prepare(ctx, user, session, "controlling", time.Minute, leftOpts); err == nil {
		t.Fatal("重复准备同一session被接受")
	}
	type result struct {
		peer *Peer
		err  error
	}
	done := make(chan result, 2)
	go func() { p, e := left.Start(ctx, user, session, rightWire); done <- result{p, e} }()
	go func() { p, e := right.Start(ctx, user, session, leftWire); done <- result{p, e} }()
	for range 2 {
		r := <-done
		if r.err != nil {
			t.Fatal(r.err)
		}
	}
	left.mu.Lock()
	client := left.entries[session].peer.Peer()
	left.mu.Unlock()
	conn, err := client.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	write := make(chan error, 1)
	go func() { _, err := io.WriteString(conn, "registry-fixture"); write <- err }()
	got := make([]byte, len("registry-fixture"))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "registry-fixture" {
		t.Fatal("准备表真实子流失败：", err)
	}
	if err := <-write; err != nil {
		t.Fatal(err)
	}
	if _, err := left.Start(ctx, user, session, rightWire); err == nil {
		t.Fatal("跨调用重放Start仍成功")
	}
	users.mu.Lock()
	users.password = ""
	users.mu.Unlock()
	right.Revoke(user)
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("撤销未关闭活动通道")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("撤销只等到读取超时")
	}
	_ = left.Close()
	_ = right.Close()
	for _, r := range []*PresharedRegistry{left, right} {
		r.mu.Lock()
		active, perUser := r.active, len(r.perUser)
		r.mu.Unlock()
		if active != 0 || perUser != 0 {
			t.Fatal("关闭后准备表仍占活动名额")
		}
	}
}

func TestPresharedRegistryLimitsAndRetiredIDs(t *testing.T) {
	users := &presharedUsers{password: "public-preshared-password"}
	r, opts := registryFixture(t, users)
	const user = "public-user-fixture"
	for i := range presharedActivePerUser {
		if _, err := r.Prepare(t.Context(), user, fmt.Sprintf("%032x", i+1), "controlled", time.Minute, opts); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.Prepare(t.Context(), user, fmt.Sprintf("%032x", 99), "controlled", time.Minute, opts); err == nil {
		t.Fatal("超过逐用户准备上限")
	}
	r.Revoke(user)
	if _, err := r.Prepare(t.Context(), user, fmt.Sprintf("%032x", 1), "controlled", time.Minute, opts); err == nil {
		t.Fatal("撤销后复用了同一准备ID")
	}
	if _, err := r.Prepare(t.Context(), user, fmt.Sprintf("%032x", 100), "controlled", time.Minute, opts); err != nil {
		t.Fatal("撤销没有释放活动名额：", err)
	}
}

func TestPresharedRegistryRevokeDuringLookupRejectsStalePrepare(t *testing.T) {
	users := &presharedUsers{password: "public-preshared-password"}
	_, opts := registryFixture(t, users)
	lookedUp, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r, err := NewPresharedRegistry(t.Context(), strings.Repeat("01", 16), func(user string) (string, bool) {
		password, valid := users.lookup(user)
		once.Do(func() { close(lookedUp); <-release })
		return password, valid
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	done := make(chan error, 1)
	go func() {
		_, err := r.Prepare(t.Context(), "public-user-fixture", strings.Repeat("02", 16), "controlled", time.Minute, opts)
		done <- err
	}()
	<-lookedUp
	// 用户可以撤销后以同一口令重新加入，不能只凭第二次口令比对放过旧请求。
	r.Revoke("public-user-fixture")
	close(release)
	if err := <-done; err == nil {
		t.Fatal("查凭据后发生的撤销被旧准备请求越过")
	}
	r.mu.Lock()
	active := r.active
	r.mu.Unlock()
	if active != 0 {
		t.Fatal("撤销竞态留下准备名额")
	}
}

func TestPresharedRegistryCanceledAndInvalidRemotePreserveEntry(t *testing.T) {
	users := &presharedUsers{password: "public-preshared-password"}
	r, opts := registryFixture(t, users)
	const user = "public-user-fixture"
	session := strings.Repeat("02", 16)
	if _, err := r.Prepare(t.Context(), user, session, "controlling", time.Minute, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(t.Context(), user, session, []byte("{}")); err == nil {
		t.Fatal("非法远端被接受")
	}
	r.mu.Lock()
	used := r.entries[session].used
	r.mu.Unlock()
	if used {
		t.Fatal("非法远端消耗了合法准备资格")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Start(ctx, user, session, nil); err != context.Canceled {
		t.Fatalf("已取消启动=%v", err)
	}
	users.mu.Lock()
	users.password = "replacement-public-password"
	users.mu.Unlock()
	if _, err := r.Start(t.Context(), user, session, nil); err == nil {
		t.Fatal("改凭据后旧准备仍接受启动")
	}
	r.Revoke(user)
	r.mu.Lock()
	active := r.active
	r.mu.Unlock()
	if active != 0 {
		t.Fatal("凭据更新撤销后仍占名额")
	}
}

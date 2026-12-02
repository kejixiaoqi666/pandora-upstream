package frawwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/transport/v5/stdnet"
)

func preparePresharedFixture(t *testing.T, role string, lifetime time.Duration, handle func(context.Context, net.Conn)) *PresharedPeer {
	t.Helper()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	p, err := PreparePreshared(t.Context(), PresharedOptions{
		PeerOptions: PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow, Handle: handle},
		Scope:       strings.Repeat("01", 16), Session: strings.Repeat("02", 16), User: "public-user-fixture",
		Role: role, Password: "public-preshared-password", Lifetime: lifetime,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func TestPresharedPeerStreamsAndSingleUse(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	left := preparePresharedFixture(t, "controlling", time.Minute, nil)
	right := preparePresharedFixture(t, "controlled", time.Minute, func(_ context.Context, conn net.Conn) { _, _ = io.Copy(conn, conn) })
	if _, err := left.Peer().Open(ctx); err == nil {
		t.Fatal("预共享建链前允许开通道")
	}
	done := make(chan error, 2)
	go func() { done <- left.Start(ctx, right.Description()) }()
	go func() { done <- right.Start(ctx, left.Description()) }()
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("预共享建链未完成")
		}
	}
	if err := left.Start(ctx, right.Description()); err == nil {
		t.Fatal("同一准备对象允许第二次建链")
	}
	for range 3 {
		conn, err := left.Peer().Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		payload := bytes.Repeat([]byte("preshared-stream-fixture"), 2000)
		written := make(chan error, 1)
		go func() { _, err := conn.Write(payload); written <- err }()
		got := make([]byte, len(payload))
		_, readErr := io.ReadFull(conn, got)
		_ = conn.Close()
		writeErr := <-written
		if readErr != nil || writeErr != nil || !bytes.Equal(got, payload) {
			t.Fatalf("预共享子流读写=%v/%v", readErr, writeErr)
		}
	}
	_ = left.Close()
	_ = right.Close()
	for _, p := range []*PresharedPeer{left, right} {
		p.peer.mu.Lock()
		live := len(p.peer.pending) + len(p.peer.channels)
		p.peer.mu.Unlock()
		if live != 0 {
			t.Fatal("预共享关闭后仍占通道名额")
		}
	}
}

func TestPresharedPeerIdentityMismatchDoesNotConsume(t *testing.T) {
	left := preparePresharedFixture(t, "controlling", time.Minute, nil)
	right := preparePresharedFixture(t, "controlled", time.Minute, nil)
	for _, field := range []string{"user", "scope", "session", "role"} {
		var params PresharedParameters
		if err := json.Unmarshal(right.Description(), &params); err != nil {
			t.Fatal(err)
		}
		switch field {
		case "user":
			params.User = "other-public-user"
		case "scope":
			params.Scope = strings.Repeat("03", 16)
		case "session":
			params.Session = strings.Repeat("03", 16)
		case "role":
			params.Role, params.DTLS.Role = left.local.Role, left.local.DTLS.Role
		}
		params, err := signPreshared(params, left.password)
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(params)
		if err := left.Start(t.Context(), wire); err == nil {
			t.Fatalf("%s不匹配仍接受", field)
		}
		left.mu.Lock()
		started := left.started
		left.mu.Unlock()
		if started || left.peer.ctx.Err() != nil {
			t.Fatal("非法描述消耗或关闭了未使用对象")
		}
	}
}

func TestPresharedPeerCloseDuringStart(t *testing.T) {
	left := preparePresharedFixture(t, "controlling", time.Minute, nil)
	right := preparePresharedFixture(t, "controlled", time.Minute, nil)
	done := make(chan error, 1)
	go func() { done <- left.Start(t.Context(), right.Description()) }()
	deadline := time.Now().Add(time.Second)
	for {
		left.mu.Lock()
		started := left.started
		left.mu.Unlock()
		if started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("未进入预共享建链")
		}
		time.Sleep(time.Millisecond)
	}
	closed := make(chan struct{})
	go func() { _ = left.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("关闭未打断预共享ICE建链")
	}
	if err := <-done; err == nil {
		t.Fatal("中断建链报告成功")
	}
}

func TestPresharedPeerCanceledStartDoesNotConsume(t *testing.T) {
	left := preparePresharedFixture(t, "controlling", time.Minute, nil)
	right := preparePresharedFixture(t, "controlled", time.Minute, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := left.Start(ctx, right.Description()); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消请求返回=%v", err)
	}
	left.mu.Lock()
	started := left.started
	left.mu.Unlock()
	if started || left.peer.ctx.Err() != nil {
		t.Fatal("已取消请求消耗或关闭了未使用的准备对象")
	}
}

func TestPresharedPeerConcurrentStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	left := preparePresharedFixture(t, "controlling", time.Minute, nil)
	right := preparePresharedFixture(t, "controlled", time.Minute, nil)
	rightDone := make(chan error, 1)
	go func() { rightDone <- right.Start(ctx, left.Description()) }()
	const callers = 8
	results := make(chan error, callers)
	for range callers {
		go func() { results <- left.Start(ctx, right.Description()) }()
	}
	successes := 0
	for range callers {
		select {
		case err := <-results:
			if err == nil {
				successes++
			}
		case <-ctx.Done():
			t.Fatal("并发预共享启动没有收尾")
		}
	}
	if successes != 1 {
		t.Fatalf("并发预共享启动成功%d次", successes)
	}
	if err := <-rightDone; err != nil {
		t.Fatal(err)
	}
	if err := left.Peer().WaitConnected(ctx); err != nil {
		t.Fatal("并发拒绝破坏了唯一成功的会话：", err)
	}
}

func TestPresharedPeerRejectsAuthenticatedWrongFingerprint(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	left := preparePresharedFixture(t, "controlling", time.Minute, nil)
	right := preparePresharedFixture(t, "controlled", time.Minute, nil)
	var params PresharedParameters
	if err := json.Unmarshal(right.Description(), &params); err != nil {
		t.Fatal(err)
	}
	params.DTLS.Fingerprints[0].Value = strings.TrimSuffix(strings.Repeat("03:", 32), ":")
	params, err := signPreshared(params, left.password)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	// 先证明MAC及描述形状有效，后面的拒绝才确实来自DTLS证书验证。
	if _, err := DecodePreshared(wire, left.password, time.Now(), left.allow); err != nil {
		t.Fatal("错指纹负例没有到达DTLS层：", err)
	}
	done := make(chan error, 2)
	go func() { done <- left.Start(ctx, wire) }()
	go func() { done <- right.Start(ctx, left.Description()) }()
	failures := 0
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				failures++
			}
		case <-ctx.Done():
			t.Fatal("错指纹只等到测试超时，没有认证失败证据")
		}
	}
	if failures == 0 || left.peer.ctx.Err() == nil || ctx.Err() != nil {
		t.Fatal("MAC正确的错误DTLS指纹未及时关闭会话")
	}
	if conn, err := left.Peer().Open(ctx); err == nil {
		_ = conn.Close()
		t.Fatal("指纹失败后仍可开目标通道")
	}
}

func TestPresharedPeerUnusedExpires(t *testing.T) {
	p := preparePresharedFixture(t, "controlling", time.Second, nil)
	select {
	case <-p.Peer().Done():
	case <-time.After(2 * time.Second):
		t.Fatal("未使用预共享对象到期未释放")
	}
	_ = p.Close()
}

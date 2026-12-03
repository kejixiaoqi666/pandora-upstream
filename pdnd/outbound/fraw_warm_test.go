package outbound

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/frawwire"
	"github.com/aegispanel/nodeagent/internal/streamframe"
	"github.com/pion/transport/v5/stdnet"
	M "github.com/sagernet/sing/common/metadata"
)

// frawWarmFixture 起一个回声信令服务端；前 failFirst 次信令直接报错，用来模拟建会话偶发失败。
func frawWarmFixture(t *testing.T, failFirst int32) (*frawOut, *atomic.Int32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	t.Cleanup(cancel)
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	loopback := func(ip net.IP) bool { return ip.IsLoopback() }
	var signals atomic.Int32
	var password atomic.Value
	password.Store("")
	echo := func(_ context.Context, c net.Conn) {
		if _, _, err := frawwire.ReadRequest(c); err != nil {
			return
		}
		stream, err := streamframe.Accept(c, true)
		if err != nil {
			return
		}
		_, _ = io.Copy(stream, stream)
	}
	handler := frawwire.NewSignalHandler(func(user string) (string, bool) { return password.Load().(string), user == "public-user-fixture" },
		func(_ context.Context, _ string, offer string) (string, error) {
			if signals.Add(1) <= failFirst {
				return "", errors.New("fixture: 信令偶发失败")
			}
			peer, err := frawwire.NewPeer(ctx, frawwire.PeerOptions{Network: network, AllowIP: loopback, AllowRemoteIP: loopback, Handle: echo})
			if err != nil {
				return "", err
			}
			t.Cleanup(func() { _ = peer.Close() })
			return peer.Answer(ctx, offer)
		})
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	pin := sha256.Sum256(server.Certificate().Raw)
	value := frawFixtureOutbound(t, server.URL, hex.EncodeToString(pin[:]))
	password.Store(value.cfg.Password)
	return value, &signals
}

func frawEcho(ctx context.Context, t *testing.T, value *frawOut) {
	t.Helper()
	c, err := value.DialTCP(ctx, M.ParseSocksaddr("127.0.0.1:9"))
	if err != nil {
		t.Fatalf("DialTCP: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte("warm")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(c, got); err != nil || string(got) != "warm" {
		t.Fatalf("回声=%q err=%v", got, err)
	}
}

// Warm 之后第一个连接直接复用已建好的会话，不再信令；Warm 可重复调用。
func TestFrawWarmEstablishesSessionBeforeFirstDial(t *testing.T) {
	value, signals := frawWarmFixture(t, 0)
	value.Warm()
	value.Warm()
	deadline := time.Now().Add(15 * time.Second)
	for {
		ready := value.firstPeer() != nil
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Warm 没有在后台建好会话")
		}
		time.Sleep(20 * time.Millisecond)
	}
	value.Warm()
	frawEcho(t.Context(), t, value)
	if got := signals.Load(); got != 1 {
		t.Fatalf("信令次数 = %d，预热后的连接应复用同一个会话（期望 1）", got)
	}
}

// 建会话第一次失败时，等待中的连接排队等重试，而不是被一次失败全部拒绝；失败原因进日志且不含端点地址。
func TestFrawConnectRetriesInsteadOfRejectingWaiters(t *testing.T) {
	value, signals := frawWarmFixture(t, 1)
	var mu sync.Mutex
	var logs []string
	value.logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, strings.TrimSpace(format))
		for _, arg := range args {
			if text, ok := arg.(string); ok {
				logs = append(logs, text)
			}
		}
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := value.DialTCP(t.Context(), M.ParseSocksaddr("127.0.0.1:9"))
			if err == nil {
				_ = c.Close()
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("并发连接在一次建会话失败后被拒绝：%v", err)
		}
	}
	if got := signals.Load(); got != 2 {
		t.Fatalf("信令次数 = %d，期望 2（失败一次后重试成功）", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logs) == 0 {
		t.Fatal("建会话失败没有记日志")
	}
	for _, line := range logs {
		if strings.Contains(line, value.cfg.Endpoint) {
			t.Fatalf("日志含端点地址：%q", line)
		}
	}
}

// 连续失败到上限后才拒绝。
func TestFrawConnectGivesUpAfterAllAttempts(t *testing.T) {
	value, signals := frawWarmFixture(t, 100)
	_, err := value.DialTCP(t.Context(), M.ParseSocksaddr("127.0.0.1:9"))
	if !errors.Is(err, errFrawConnect) {
		t.Fatalf("err = %v，期望 errFrawConnect", err)
	}
	if got := signals.Load(); got != frawConnectAttempts {
		t.Fatalf("信令次数 = %d，期望 %d", got, frawConnectAttempts)
	}
}

// 一条会话 64 个通道占满后，第 65 个连接不排队，而是再建一条会话立刻拿到通道（11-17 真机：
// Chrome 8K、Telegram 等一起开连接，排队等名额把拨号拖到超时，被判成节点故障）。
func TestFrawDialOpensSecondSessionWhenFull(t *testing.T) {
	value, signals := frawWarmFixture(t, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	conns := make([]net.Conn, 0, 65)
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for i := range 65 {
		c, err := value.DialTCP(ctx, M.ParseSocksaddr("127.0.0.1:9"))
		if err != nil {
			t.Fatalf("第 %d 个 DialTCP: %v", i+1, err)
		}
		conns = append(conns, c)
	}
	if got := signals.Load(); got != 2 {
		t.Fatalf("信令次数 = %d，期望 2（第 65 个连接应触发第二条会话）", got)
	}
	_ = conns[64].SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conns[64].Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(conns[64], got); err != nil || string(got) != "ping" {
		t.Fatalf("第二条会话上的回声 = %q err=%v", got, err)
	}
}

// 会话数也到上限（这里压成 1 条）时，多出来的连接排队等名额，名额一空就拿到，而不是被拒绝。
func TestFrawDialQueuesWhenAllSessionsFull(t *testing.T) {
	value, _ := frawWarmFixture(t, 0)
	value.maxPeers = 1
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	conns := make([]net.Conn, 0, 64)
	for range 64 {
		c, err := value.DialTCP(ctx, M.ParseSocksaddr("127.0.0.1:9"))
		if err != nil {
			t.Fatalf("占满名额时 DialTCP: %v", err)
		}
		conns = append(conns, c)
	}
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	got := make(chan error, 1)
	go func() {
		c, err := value.DialTCP(ctx, M.ParseSocksaddr("127.0.0.1:9"))
		if err == nil {
			_ = c.Close()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("名额已满时第 65 个连接不应立即返回：%v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = conns[0].Close()
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("释放名额后排队连接失败：%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("释放名额后排队连接没有拿到名额")
	}
}

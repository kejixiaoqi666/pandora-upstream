package certs

import (
	"errors"
	"net"
	"testing"
	"time"
)

// 一个进程里有多个证书管理（每个面板一个）时，HTTP-01 验证要排队：
// issuer.obtain 在拿到进程级互斥之前不碰验证端口。
func TestObtainHTTP01WaitsForProcessWideChallengeLock(t *testing.T) {
	// 占住一个端口，obtain 一旦越过互斥就会因为「验证端口被占用」立刻返回，借此看它有没有排队。
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	is := &issuer{httpPort: port}

	release := lockHTTP01Challenge()
	done := make(chan error, 1)
	go func() {
		_, _, err := is.obtain(t.Context(), "node.example.com", nil, nil)
		done <- err
	}()

	select {
	case err := <-done:
		release()
		t.Fatalf("别的管理器还握着 HTTP-01 互斥，obtain 却已返回：%v", err)
	case <-time.After(150 * time.Millisecond):
	}

	release()
	select {
	case err := <-done:
		var ie *issueError
		if !errors.As(err, &ie) || ie.code != ReasonChallengePortBusy {
			t.Fatalf("放开互斥后应报验证端口被占用，实际：%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("放开互斥后 obtain 仍没有返回")
	}
}

func TestLockHTTP01ChallengeExcludesOthers(t *testing.T) {
	release := lockHTTP01Challenge()
	entered := make(chan struct{})
	go func() {
		defer lockHTTP01Challenge()()
		close(entered)
	}()
	select {
	case <-entered:
		t.Fatal("互斥没有挡住第二个持有者")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("释放后第二个持有者没有进来")
	}
}

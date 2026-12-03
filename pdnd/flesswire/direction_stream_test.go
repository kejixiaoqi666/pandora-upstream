package flesswire

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func directionStreamFixture(t *testing.T) (*directionStream, *directionStream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	upClient, upServer := net.Pipe()
	server := newDirectionStream(ctx, upServer, true, newDirectionBudget())
	client := newDirectionStream(ctx, upClient, false, nil)
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	attachDirectionFixture(t, client, server, 1)
	return client, server
}

func attachDirectionFixture(t *testing.T, client, server *directionStream, generation uint64) {
	t.Helper()
	left, right := net.Pipe()
	offset := client.receiver.position()
	if err := client.attachDownlink(left, generation, offset); err != nil {
		_ = left.Close()
		_ = right.Close()
		t.Fatal(err)
	}
	if err := server.attachDownlink(right, generation, offset); err != nil {
		_ = right.Close()
		t.Fatal(err)
	}
}

func TestDirectionStreamHalfCloseRoundTrip(t *testing.T) {
	client, server := directionStreamFixture(t)
	result := make(chan error, 1)
	go func() {
		body, err := io.ReadAll(server)
		if err == nil {
			_, err = server.Write(append([]byte("reply:"), body...))
		}
		if err == nil {
			err = server.CloseWrite()
		}
		result <- err
	}()
	body := bytes.Repeat([]byte("upload-fixture"), 4000)
	if _, err := client.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(client)
	if err != nil || !bytes.Equal(got, append([]byte("reply:"), body...)) {
		t.Fatalf("响应字节=%d err=%v", len(got), err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestDirectionStreamDownlinkReplacementPreservesBytes(t *testing.T) {
	client, server := directionStreamFixture(t)
	first := bytes.Repeat([]byte("first-fixture"), 2000)
	if _, err := server.Write(first); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(first))
	if _, err := io.ReadFull(client, got); err != nil || !bytes.Equal(got, first) {
		t.Fatal("首次下行不一致：", err)
	}
	// 等待接收器完成完整帧消费，再停止旧路径；不能把测试读取返回当成ACK已到服务器。
	deadline := time.Now().Add(time.Second)
	for client.receiver.position() != uint64(len(first)) {
		if time.Now().After(deadline) {
			t.Fatal("接收位置未更新")
		}
		time.Sleep(time.Millisecond)
	}
	client.mu.Lock()
	old := client.down
	client.mu.Unlock()
	_ = old.Close()
	second := bytes.Repeat([]byte("second-fixture"), 3000)
	if _, err := server.Write(second); err != nil {
		t.Fatal(err)
	}
	attachDirectionFixture(t, client, server, 2)
	finDone := make(chan error, 1)
	go func() { finDone <- server.CloseWrite() }()
	got, err := io.ReadAll(client)
	if err != nil || !bytes.Equal(got, second) {
		t.Fatalf("换路后字节=%d want=%d err=%v", len(got), len(second), err)
	}
	if err := <-finDone; err != nil {
		t.Fatal(err)
	}
	// 原上行仍有效，没有重建逻辑流或目标请求。
	done := make(chan error, 1)
	go func() { _, err := client.Write([]byte("alive")); done <- err }()
	var alive [5]byte
	if _, err := io.ReadFull(server, alive[:]); err != nil || string(alive[:]) != "alive" {
		t.Fatal("换路使原上行断开：", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDirectionStreamUpdatingWriteDeadlineInterruptsWait(t *testing.T) {
	_, server := directionStreamFixture(t)
	// 没有逻辑读者消费下行，ACK无法推进，填满回放窗口后写入必须等待。
	if _, err := server.Write(make([]byte, directionWindowBytes)); err != nil {
		t.Fatal(err)
	}
	if err := server.SetWriteDeadline(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := server.Write([]byte{1}); done <- err }()
	time.Sleep(20 * time.Millisecond)
	if err := server.SetWriteDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("更新写截止返回=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("更新写截止未打断已有背压等待")
	}
}

func TestDirectionStreamClearingDeadlineKeepsUpdatesEffective(t *testing.T) {
	_, server := directionStreamFixture(t)
	if _, err := server.Write(make([]byte, directionWindowBytes)); err != nil {
		t.Fatal(err)
	}
	if err := server.SetWriteDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	// 确认第一次截止已触发，再清除。旧通知channel此时已经关闭。
	time.Sleep(40 * time.Millisecond)
	if err := server.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := server.Write([]byte{1}); done <- err }()
	time.Sleep(20 * time.Millisecond)
	if err := server.SetWriteDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("清除再更新写截止=%v", err)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("清除截止后已有写入不再响应新截止")
	}
}

func TestDirectionStreamResumeRejectsInvalidOffsetWithoutReplacement(t *testing.T) {
	client, server := directionStreamFixture(t)
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	server.mu.Lock()
	old := server.down
	server.mu.Unlock()
	if err := server.attachDownlink(right, 2, 1); err == nil {
		t.Fatal("尚未发送的offset被当作恢复点")
	}
	server.mu.Lock()
	unchanged := server.down == old && server.generation == 1
	server.mu.Unlock()
	if !unchanged {
		t.Fatal("恢复拒绝仍替换了旧路径")
	}
	if _, err := server.Write([]byte("old-path-alive")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("old-path-alive"))
	if _, err := io.ReadFull(client, got); err != nil || string(got) != "old-path-alive" {
		t.Fatal("恢复拒绝使旧路径断开：", err)
	}
}

func TestDirectionStreamMalformedDownlinkClosesSession(t *testing.T) {
	upClient, upServer := net.Pipe()
	defer upServer.Close()
	client := newDirectionStream(t.Context(), upClient, false, nil)
	defer client.Close()
	left, right := net.Pipe()
	defer right.Close()
	if err := client.attachDownlink(left, 1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := right.Write([]byte{255, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-client.ctx.Done():
	case <-time.After(200 * time.Millisecond):
		t.Fatal("非法下行帧被当成可重试断路，未终止逻辑会话")
	}
}

func TestDirectionStreamExpiredWriteDeadlineRejectsBeforeBuffering(t *testing.T) {
	_, server := directionStreamFixture(t)
	for range 100 {
		if err := server.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
		if n, err := server.Write([]byte{1}); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("过期截止仍接受写入：n=%d err=%v", n, err)
		}
		if err := server.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDirectionStreamFullDuplexDoesNotBlockACKs(t *testing.T) {
	client, server := directionStreamFixture(t)
	// 逻辑目标先发大响应再读上传；上行仍须能够传递下行累计ACK。
	body := bytes.Repeat([]byte("duplex-fixture"), 180000)
	done := make(chan error, 2)
	go func() {
		_, err := client.Write(body)
		if err == nil {
			err = client.CloseWrite()
		}
		done <- err
	}()
	go func() {
		_, err := server.Write(body)
		if err == nil {
			err = server.CloseWrite()
		}
		if err == nil {
			got, readErr := io.ReadAll(server)
			err = readErr
			if err == nil && !bytes.Equal(got, body) {
				err = io.ErrUnexpectedEOF
			}
		}
		done <- err
	}()
	got, err := io.ReadAll(client)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("全双工响应=%d err=%v", len(got), err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestDirectionStreamCloseUnblocksReaders(t *testing.T) {
	client, server := directionStreamFixture(t)
	results := make(chan error, 2)
	for _, s := range []*directionStream{client, server} {
		go func() { _, err := s.Read(make([]byte, 1)); results <- err }()
	}
	_ = client.Close()
	_ = server.Close()
	for range 2 {
		select {
		case err := <-results:
			if err == nil {
				t.Fatal("关闭后仍成功读取")
			}
		case <-time.After(time.Second):
			t.Fatal("关闭未唤醒读取")
		}
	}
}

// 代次规则：服务端允许跳代（被替换的代次没接上就有下一代，见 directionOwner.abandon），只要求递增；
// 客户端每次迁移只接下一代，跳代即拒，这条不变量不随服务端放宽。
func TestDirectionStreamGenerationRules(t *testing.T) {
	client, server := directionStreamFixture(t)
	offset := client.receiver.position()
	skipped, other := net.Pipe()
	defer other.Close()
	if err := client.attachDownlink(skipped, 3, offset); !errors.Is(err, errDirectionTicket) {
		_ = skipped.Close()
		t.Fatalf("客户端从第 1 代跳到第 3 代应被拒，实际 %v", err)
	}
	_ = skipped.Close()
	next, peer := net.Pipe()
	defer peer.Close()
	if err := server.attachDownlink(next, 3, offset); err != nil {
		t.Fatalf("服务端应允许从第 1 代跳到第 3 代：%v", err)
	}
	for _, generation := range []uint64{3, 2} {
		stale, stalePeer := net.Pipe()
		if err := server.attachDownlink(stale, generation, offset); !errors.Is(err, errDirectionTicket) {
			t.Fatalf("服务端已在第 3 代，第 %d 代应被拒，实际 %v", generation, err)
		}
		_ = stale.Close()
		_ = stalePeer.Close()
	}
}

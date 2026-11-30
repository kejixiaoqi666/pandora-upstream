package xhttp

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// TestXHTTPPacketConnConcurrentWrites（审查 X3）：net.Conn 允许并发 Write。原先序号在
// 锁内分配、入队在锁外等，高序号占满下行队列后低序号进不去，读端等低序号——死锁。
func TestXHTTPPacketConnConcurrentWrites(t *testing.T) {
	for attempt := 0; attempt < 50; attempt++ {
		up, _ := NewPacketQueue(2)
		down, _ := NewPacketQueue(2)
		ctx, cancel := context.WithCancel(context.Background())
		conn := NewPacketConn(ctx, &PacketDuplex{Uplink: up, Downlink: down})
		const writers, perWriter = 3, 200
		var wg sync.WaitGroup
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < perWriter; i++ {
					if _, err := conn.Write([]byte{byte(w)}); err != nil {
						return
					}
				}
			}(w)
		}
		var readErr error
		for i := 0; i < writers*perWriter; i++ {
			rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, err := down.Read(rctx)
			rcancel()
			if err != nil {
				readErr = err
				break
			}
		}
		cancel()
		wg.Wait()
		if readErr != nil {
			t.Fatalf("第 %d 次：下行读卡住（死锁）：%v", attempt, readErr)
		}
	}
}

// TestXHTTPAppendWaitCancelLeavesNoGap（审查 X4）：AppendWait 等位置时被取消，原先
// 序号已经占掉，留下空洞，之后排进去的数据永远读不到。
func TestXHTTPAppendWaitCancelLeavesNoGap(t *testing.T) {
	q, _ := NewPacketQueue(1)
	bg := context.Background()
	if err := q.AppendWait(bg, []byte("a")); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(bg, 30*time.Millisecond)
	defer cancel()
	if err := q.AppendWait(short, []byte("b")); err == nil {
		t.Fatal("队列满且 ctx 到期，AppendWait 应返回错误")
	}
	if p, err := q.Read(bg); err != nil || string(p.Payload) != "a" {
		t.Fatalf("read = %q, %v", p.Payload, err)
	}
	if err := q.AppendWait(bg, []byte("c")); err != nil {
		t.Fatal(err)
	}
	rctx, rcancel := context.WithTimeout(bg, time.Second)
	defer rcancel()
	if p, err := q.Read(rctx); err != nil || string(p.Payload) != "c" {
		t.Fatalf("取消之后排进去的数据读不到：%q, %v（空洞）", p.Payload, err)
	}
}

// TestXHTTPErrorResponsesCarryNoText（审查 X8）：出错响应只给状态码、不带文本。原先
// 会话出错时把 Go 的错误文本写进响应体，是现成的指纹（Xray 只回状态码）。
func TestXHTTPErrorResponsesCarryNoText(t *testing.T) {
	c, err := ParseConfig(map[string]any{"path": "/xhttp", "host": "edge.example"})
	if err != nil {
		t.Fatal(err)
	}
	server := Server{Config: c, Handler: func(context.Context, Session) error {
		return errors.New("internal detail")
	}}
	for _, tc := range []struct {
		name, method, url string
	}{
		{"host 不符", http.MethodPost, "https://other.example/xhttp/"},
		{"元数据无效", http.MethodPost, "https://edge.example/xhttp/s/notanumber/"},
		{"方法不符", http.MethodPut, "https://edge.example/xhttp/"},
		{"会话出错", http.MethodPost, "https://edge.example/xhttp/s/0/"},
	} {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.url, bytes.NewReader([]byte("x"))))
		if recorder.Code < 400 || recorder.Body.Len() != 0 {
			t.Errorf("%s：status=%d body=%q", tc.name, recorder.Code, recorder.Body.String())
		}
	}
}

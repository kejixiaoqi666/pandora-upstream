package kernel

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestXHTTPUnauthSessionsCannotPinMemory（审查 X1）：auto 节点上，未认证客户端用
// 随机会话 id 发 seq≥1 的 packet-up 包（永远不发 seq 0，所以永远到不了认证），
// 原先每个会话能钉住 30 包 × 1MB，会话数不设上限，到 10 秒请求头截止才释放：
// 20 个会话实测 heap 涨 219MB。未认证会话的待处理字节必须按会话、按入站封顶。
func TestXHTTPUnauthSessionsCannotPinMemory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	base, adapter := startAutoXHTTPVLESS(t, ctx, 7601, uuid.New())
	transport := h2cTestTransport(nil)
	defer transport.CloseIdleConnections()
	const sessions, posts, size = 20, 10, 1_000_000
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	body := bytes.Repeat([]byte{0xAA}, size)
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for s := 0; s < sessions; s++ {
		id := "pin-" + strconv.Itoa(s)
		for seq := 1; seq <= posts; seq++ {
			wg.Add(1)
			go func(id string, seq int) {
				defer wg.Done()
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/xhttp/"+id+"/"+strconv.Itoa(seq), bytes.NewReader(body))
				resp, err := transport.RoundTrip(req)
				if err != nil {
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				mu.Lock()
				codes[resp.StatusCode]++
				mu.Unlock()
			}(id, seq)
		}
	}
	wg.Wait()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	delta := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) >> 20
	// 断言看会话中转自己记的账，不看 heap：heap 是整个测试进程的，前面用例收尾的
	// 连接、race 检测器都会抖它（检查机上就抖红过一次）。heap 只记日志备查。
	stats := adapter.xhttpBroker.Stats()
	pinned, used, limit := stats.PinnedBytes, stats.BudgetUsed, stats.BudgetLimit
	if stats.MaxSessionBytes > stats.SessionBytesLimit {
		t.Errorf("单个未认证会话钉住 %d 字节，超过上限 %d", stats.MaxSessionBytes, stats.SessionBytesLimit)
	}
	t.Logf("status=%v pinned=%dMB budget=%d/%d heap delta=%dMB", codes, pinned>>20, used, limit, delta)
	if pinned > limit || used > limit || used != pinned {
		t.Fatalf("未认证会话钉住 %d 字节、预算记账 %d，上限 %d", pinned, used, limit)
	}
	if codes[http.StatusServiceUnavailable] == 0 || codes[http.StatusOK] == sessions*posts {
		t.Fatalf("超出预算的上行包没有被拒：%v", codes)
	}
}

// TestXHTTPSecondStreamUpRejected（审查 X5）：同一会话只许一条上行。原先第二条
// stream-up（或 packet-up 包）也被收下，知道会话 id 的第三方能往别人的上行里插数据。
// Xray 对第二条 stream-up 回 409。
func TestXHTTPSecondStreamUpRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id := uuid.New()
	base, _ := startAutoXHTTPVLESS(t, ctx, 7602, id)
	victim, attacker := h2cTestTransport(nil), h2cTestTransport(nil)
	defer victim.CloseIdleConnections()
	defer attacker.CloseIdleConnections()
	session := "victim-" + uuid.NewString()
	getReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/xhttp/"+session+"/", nil)
	getResp, err := victim.RoundTrip(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	vR, vW := io.Pipe()
	defer vW.Close()
	vReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/xhttp/"+session+"/", vR)
	go func() {
		if resp, err := victim.RoundTrip(vReq); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	_, _ = vW.Write(append(vlessTCPRequestHeader(id), []byte("victim|")...))
	readVLESSEcho(t, getResp.Body, []byte("victim|"))
	for _, path := range []string{"/xhttp/" + session + "/", "/xhttp/" + session + "/5/"} {
		aReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader([]byte("INJECTED")))
		aResp, err := attacker.RoundTrip(aReq)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, aResp.Body)
		_ = aResp.Body.Close()
		if aResp.StatusCode != http.StatusConflict {
			t.Fatalf("第二条上行 %s 回 %d，应为 409", path, aResp.StatusCode)
		}
	}
	got := make([]byte, 1)
	done := make(chan error, 1)
	go func() { _, err := io.ReadFull(getResp.Body, got); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("受害方下行收到了注入的字节：%q, %v", got, err)
	case <-time.After(500 * time.Millisecond):
	}
}

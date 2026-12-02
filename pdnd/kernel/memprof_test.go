//go:build memprof

package kernel

// 批 6 本机内存剖析夹具（不进 CI：build tag memprof）。
// 跑法：PDND_MEMPROF_OUT=/tmp/x go test -tags memprof -run TestMemProfile -v ./kernel/
// 量两件事：经典 Shadowsocks 入站接入 1 万用户的堆增量；3000 条已鉴权空闲长连接的堆、栈与 goroutine 增量。
// 客户端不起 goroutine、上游听端只收不读，所以 goroutine 与栈全是服务端的；堆里含两端 socket 对象（每条约几百字节）。

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"testing"
	"time"

	SS "github.com/sagernet/sing-shadowsocks2"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
)

func memSnap() runtime.MemStats {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m
}

func TestMemProfile(t *testing.T) {
	const users, conns = 10000, 3000
	out := os.Getenv("PDND_MEMPROF_OUT")
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	held := make(chan net.Conn, conns+16)
	go func() {
		for {
			c, err := upstream.Accept()
			if err != nil {
				return
			}
			held <- c
		}
	}()
	port := reserveTCPAndUDPPort(t)
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "shadowsocks", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"method": "aes-128-gcm"}}}
	value, err := newShadowsocksAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*shadowsocksAdapter)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(upstream.Addr().(*net.TCPAddr)).Unwrap()}
	if err := a.Start(ctx, spec, AdapterHooks{DataPlane: plane}); err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	base := memSnap()
	list := make([]core.User, users)
	for i := range list {
		list[i] = core.User{ID: int64(i + 1), UUID: "memprof-user-" + strconv.Itoa(i)}
	}
	if err := a.AddUsers(list); err != nil {
		t.Fatal(err)
	}
	afterUsers := memSnap()
	t.Logf("1 万用户：堆 +%.1f MB", float64(afterUsers.HeapInuse-base.HeapInuse)/1e6)

	g0 := runtime.NumGoroutine()
	clients := make([]net.Conn, 0, conns)
	for i := 0; i < conns; i++ {
		raw, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}
		// 同一个用户会撞每用户上限；轮着用前 conns 个用户，密码就是 UUID。
		method, err := SS.CreateMethod(context.Background(), "aes-128-gcm", SS.MethodOptions{Password: list[i%users].UUID})
		if err != nil {
			t.Fatal(err)
		}
		s := method.DialEarlyConn(raw, M.ParseSocksaddrHostPort("127.0.0.1", 443))
		if _, err := s.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		clients = append(clients, raw)
	}
	deadline := time.Now().Add(30 * time.Second)
	for len(held) < conns && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(time.Second)
	afterConns := memSnap()
	n := float64(len(held))
	t.Logf("%d 条空闲连接（上游收到 %d）：堆 +%.1f KB/条，栈 +%.1f KB/条，goroutine +%.2f/条，合计 %.1f KB/条",
		conns, len(held),
		float64(afterConns.HeapInuse-afterUsers.HeapInuse)/n/1e3,
		float64(afterConns.StackInuse-afterUsers.StackInuse)/n/1e3,
		float64(runtime.NumGoroutine()-g0)/n,
		float64((afterConns.HeapInuse+afterConns.StackInuse)-(afterUsers.HeapInuse+afterUsers.StackInuse))/n/1e3)
	if out != "" {
		f, err := os.Create(filepath.Join(out, "heap.pprof"))
		if err == nil {
			_ = pprof.WriteHeapProfile(f)
			_ = f.Close()
		}
		g, err := os.Create(filepath.Join(out, "goroutine.txt"))
		if err == nil {
			_ = pprof.Lookup("goroutine").WriteTo(g, 1)
			_ = g.Close()
		}
	}
	for _, c := range clients {
		_ = c.Close()
	}
}

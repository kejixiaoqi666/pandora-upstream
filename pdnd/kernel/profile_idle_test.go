//go:build profile

package kernel

// 空闲长连接的每连接内存去向（候选 ③ 的量尺）。不进默认套件：
//
//	go test -tags profile -run TestProfileIdleReality -v ./kernel
//	PDND_IDLE_CONNS=3000 PDND_IDLE_HEAP=/tmp/idle-heap.out go test -tags profile -run TestProfileIdleReality -v ./kernel
//	go tool pprof -sample_index=inuse_space -top -focus 'nodeagent/(internal/reality|kernel|core)' kernel.test /tmp/idle-heap.out
//
// 真 REALITY + VLESS 入站，上游是回声服务；客户端是 Xray 的 REALITY 客户端，与服务端同进程，
// 看服务端那一半时按包路径 focus。

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/google/uuid"
	M "github.com/sagernet/sing/common/metadata"
	xnet "github.com/xtls/xray-core/common/net"
	xrayreality "github.com/xtls/xray-core/transport/internet/reality"
)

func TestProfileIdleReality(t *testing.T) {
	conns := 2000
	if v, err := strconv.Atoi(os.Getenv("PDND_IDLE_CONNS")); err == nil && v > 0 {
		conns = v
	}
	echo := startProfileEcho(t)
	decoyRaw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer decoyRaw.Close()
	decoyTLS := tls.NewListener(decoyRaw, testXHTTPServerTLSConfig(t))
	go func() {
		for {
			conn, acceptErr := decoyTLS.Accept()
			if acceptErr != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(io.Discard, conn) }()
		}
	}()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	shortID := [8]byte{7, 7, 0, 1, 2, 3, 4, 5}
	port := reserveTCPPort(t)
	id := uuid.New()
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "vless", Listen: "127.0.0.1", Port: port, Raw: map[string]any{
		"security": "reality", "flow": FlowVision,
		"dest": decoyRaw.Addr().String(), "server_names": []any{"example.com"},
		"private_key": base64.RawURLEncoding.EncodeToString(key.Bytes()), "short_ids": []any{"0707000102030405"},
	}}}
	adapterValue, err := newVLESSAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter := adapterValue.(*vlessAdapter)
	if err := adapter.AddUsers([]core.User{{ID: 7501, UUID: id.String()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target := echo.Addr().(*net.TCPAddr)
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &vlessTestPlane{target: M.SocksaddrFromNet(target).Unwrap()}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	baseG := runtime.NumGoroutine()

	header := append([]byte{vlessVersion}, id[:]...)
	header = append(header, 0) // 无 addons：普通 VLESS（不声明 flow），REALITY 外层一直在
	header = append(header, vlessTCP)
	header = binary.BigEndian.AppendUint16(header, uint16(target.Port))
	header = append(header, 1)
	header = append(header, target.IP.To4()...)
	opened := make([]net.Conn, 0, conns)
	defer func() {
		for _, c := range opened {
			_ = c.Close()
		}
	}()
	buf := make([]byte, 8)
	for i := 0; i < conns; i++ {
		raw, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 5*time.Second)
		if err != nil {
			t.Fatalf("第 %d 条拨号: %v", i, err)
		}
		outer, err := xrayreality.UClient(raw, &xrayreality.Config{Fingerprint: "chrome", ServerName: "example.com", PublicKey: key.PublicKey().Bytes(), ShortId: shortID[:]}, ctx, xnet.TCPDestination(xnet.ParseAddress("127.0.0.1"), xnet.Port(port)))
		if err != nil {
			t.Fatalf("第 %d 条 REALITY 握手: %v", i, err)
		}
		_ = outer.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := outer.Write(append(append([]byte(nil), header...), 'p', 'i', 'n', 'g')); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(outer, buf[:6]); err != nil { // 2 字节响应头 + 4 字节回显
			t.Fatalf("第 %d 条回显: %v", i, err)
		}
		_ = outer.SetDeadline(time.Time{})
		opened = append(opened, outer)
	}
	time.Sleep(2 * time.Second)
	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	perConnHeap := float64(after.HeapInuse-before.HeapInuse) / float64(conns) / 1024
	perConnStack := float64(after.StackInuse-before.StackInuse) / float64(conns) / 1024
	perConnSys := float64(after.Sys-before.Sys) / float64(conns) / 1024
	t.Logf("%d 条空闲 REALITY 连接（含同进程的 Xray 客户端那一半）：每条 HeapInuse %.1f KB、StackInuse %.1f KB、Sys %.1f KB；goroutine %d → %d（每条 %.1f）",
		conns, perConnHeap, perConnStack, perConnSys, baseG, runtime.NumGoroutine(), float64(runtime.NumGoroutine()-baseG)/float64(conns))
	if path := os.Getenv("PDND_IDLE_HEAP"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := pprof.Lookup("heap").WriteTo(f, 0); err != nil {
			t.Fatal(err)
		}
	}
}

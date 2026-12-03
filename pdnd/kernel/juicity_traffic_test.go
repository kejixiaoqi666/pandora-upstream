package kernel

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	quic "github.com/apernet/quic-go"
	"github.com/google/uuid"
)

// Juicity 的会话按整条 QUIC 连接登记，handleConn 不等流结束就注销。这里直接注销外层会话、
// 快照一次，再让还开着的 TCP 流转发尾块：尾块必须记到用户名下（原先流用的是外层会话的
// 计数器，那次快照就把它删了），流结束后计数器还回去、被快照删掉。
func TestJuicityTCPStreamCountedAfterOuterClose(t *testing.T) {
	certPath, keyPath := testXHTTPServerCertFiles(t)
	probe, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	_ = probe.Close()
	const userID = "6b0f3c2e-4d1a-4c8e-9f2b-1a7d3e5c9b01"
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "juicity", Listen: "127.0.0.1", Port: port, Raw: map[string]any{
		"cert_path": certPath, "key_path": keyPath, "network": "udp",
	}}}
	adapterValue, err := newJuicityAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter := adapterValue.(*juicityAdapter)
	upstreamEnd, upstream := net.Pipe()
	defer upstreamEnd.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: singMuxPipePlane{upstream: upstream}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	const id = 9101
	if err := adapter.AddUsers([]core.User{{ID: id, UUID: userID}}); err != nil {
		t.Fatal(err)
	}

	client, err := quic.DialAddr(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), &tls.Config{
		InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, NextProtos: []string{"h3"}, ServerName: "localhost",
	}, &quic.Config{HandshakeIdleTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseWithError(0, "test complete") }()
	uid, err := uuid.Parse(userID)
	if err != nil {
		t.Fatal(err)
	}
	state := client.ConnectionState().TLS
	token, err := state.ExportKeyingMaterial(string(uid[:]), []byte(userID), 32)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := client.OpenUniStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Write(append(append([]byte{juicityVersion, juicityAuthenticate}, uid[:]...), token...)); err != nil {
		t.Fatal(err)
	}
	if err := auth.Close(); err != nil {
		t.Fatal(err)
	}
	stream, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	header := append([]byte{juicityNetworkTCP}, marshalJuicityAddress(juicityAddress{typ: 3, Host: "echo.test", Port: 80})...)
	if _, err := stream.Write(append(header, "head-up"...)); err != nil {
		t.Fatal(err)
	}
	// readFull 在 r 上读齐 want，读不到就失败。
	readFull := func(r io.Reader, deadline func(time.Time) error, want string) {
		t.Helper()
		_ = deadline(time.Now().Add(3 * time.Second))
		got := make([]byte, len(want))
		if _, err := io.ReadFull(r, got); err != nil || string(got) != want {
			t.Fatalf("读到 %q err=%v，期望 %q", got, err, want)
		}
	}
	readFull(upstreamEnd, upstreamEnd.SetReadDeadline, "head-up")

	// 外层会话注销（handleConn 的 defer 只会在连接断开时再调一次，sync.Once 不会重复减）。
	adapter.sessions.mu.Lock()
	var outer *userSession
	for sess := range adapter.sessions.conns[id] {
		outer = sess
	}
	adapter.sessions.mu.Unlock()
	if outer == nil {
		t.Fatal("没找到这条 QUIC 连接的会话")
	}
	outer.close()
	first := adapter.sessions.snapshot()

	go func() { _, _ = upstreamEnd.Write([]byte("tail-down-last-chunk")) }()
	readFull(stream, stream.SetReadDeadline, "tail-down-last-chunk")
	if _, err := stream.Write([]byte("tail-up")); err != nil {
		t.Fatal(err)
	}
	readFull(upstreamEnd, upstreamEnd.SetReadDeadline, "tail-up")
	_ = stream.Close()
	_ = upstreamEnd.Close()

	wantUp, wantDown := int64(len("head-up")+len("tail-up")), int64(len("tail-down-last-chunk"))
	up, down := sumTraffic(first)
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		u, d := sumTraffic(adapter.sessions.snapshot())
		up, down = up+u, down+d
		if up == wantUp && down == wantDown && trafficCounters(&adapter.sessions) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("外层注销后流的流量：上行 %d 下行 %d，期望 %d / %d；计数器还留着 %d 个",
				up, down, wantUp, wantDown, trafficCounters(&adapter.sessions))
		}
	}
}

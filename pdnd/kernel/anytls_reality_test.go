package kernel

import (
	"bufio"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	xnet "github.com/xtls/xray-core/common/net"
	xrayreality "github.com/xtls/xray-core/transport/internet/reality"
)

// AnyTLS 跑在 REALITY 上：握手借用 dest 的真实站点，服务端只要 x25519 私钥，不碰证书。

func anyTLSRealityRaw(t *testing.T, dest string) (map[string]any, *ecdh.PrivateKey, [8]byte) {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	shortID := [8]byte{9, 8, 7, 6, 5, 4, 3, 2}
	return map[string]any{
		"security":     "reality",
		"dest":         dest,
		"server_names": []string{"example.com"},
		"private_key":  base64.RawURLEncoding.EncodeToString(key.Bytes()),
		"short_ids":    []string{"0908070605040302"},
	}, key, shortID
}

func TestAnyTLSRealityValidate(t *testing.T) {
	good, _, _ := anyTLSRealityRaw(t, "www.example.com:443")
	spec := func(raw map[string]any) InboundSpec {
		return InboundSpec{Config: core.InboundConfig{Protocol: "anytls", Port: 443, Raw: raw}}
	}
	a := &anyTLSAdapter{}
	if err := a.Validate(spec(good)); err != nil {
		t.Fatalf("REALITY 不要证书，应通过：%v", err)
	}
	withFallback := map[string]any{"fallback": "decoy.example.net:80"}
	for k, v := range good {
		withFallback[k] = v
	}
	if err := a.Validate(spec(withFallback)); err != nil {
		t.Fatalf("REALITY 配回落应通过：%v", err)
	}

	for name, mutate := range map[string]func(map[string]any){
		"缺 dest":           func(m map[string]any) { delete(m, "dest") },
		"缺 server_names":   func(m map[string]any) { delete(m, "server_names") },
		"私钥不是 32 字节":       func(m map[string]any) { m["private_key"] = "AAAA" },
		"short_id 奇数位":     func(m map[string]any) { m["short_ids"] = []string{"abc"} },
		"REALITY 又开证书 TLS": func(m map[string]any) { m["tls"] = true },
		"padding 为空":       func(m map[string]any) { m["padding_scheme"] = []any{""} },
		"security 写了未知值":   func(m map[string]any) { m["security"] = "tls" },
		"回落目标不是 host:port": func(m map[string]any) { m["fallback"] = "not-an-address" },
	} {
		t.Run(name, func(t *testing.T) {
			raw := map[string]any{}
			for k, v := range good {
				raw[k] = v
			}
			mutate(raw)
			if err := a.Validate(spec(raw)); err == nil {
				t.Fatalf("应被拒：%v", raw)
			}
		})
	}
}

func startAnyTLSReality(t *testing.T) (adapter *anyTLSAdapter, port int, key *ecdh.PrivateKey, shortID [8]byte, decoy string, errs func() []string) {
	t.Helper()
	decoyRaw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = decoyRaw.Close() })
	decoyTLS := testXHTTPServerTLSConfig(t)
	decoyTLS.NextProtos = []string{"h2", "http/1.1"}
	decoyListener := tls.NewListener(decoyRaw, decoyTLS)
	go func() {
		for {
			conn, acceptErr := decoyListener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()
	raw, key, shortID := anyTLSRealityRaw(t, decoyRaw.Addr().String())
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "anytls", Listen: "127.0.0.1", Port: port, Raw: raw}}
	adapterValue, err := newAnyTLSAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter = adapterValue.(*anyTLSAdapter)
	if err := adapter.AddUsers([]core.User{{ID: 88, UUID: "anytls-reality-secret"}}); err != nil {
		t.Fatal(err)
	}
	var collected []string
	var mu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := adapter.Start(ctx, spec, AdapterHooks{
		DataPlane: &hysteriaEchoPlane{},
		OnConnError: func(ce ConnError) {
			mu.Lock()
			collected = append(collected, fmt.Sprintf("[%s] %v", ce.Stage, ce.Err))
			mu.Unlock()
		},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	return adapter, port, key, shortID, decoyRaw.Addr().String(), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), collected...)
	}
}

// 口令不对的 REALITY 客户端：REALITY 握手通过之后 AnyTLS 认证失败，回中性 404 而不是断开。
func TestAnyTLSRealityWrongPasswordGetsNeutralPage(t *testing.T) {
	_, port, key, shortID, _, errs := startAnyTLSReality(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	raw, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	client, err := xrayreality.UClient(raw, &xrayreality.Config{Fingerprint: "chrome", ServerName: "example.com", PublicKey: key.PublicKey().Bytes(), ShortId: shortID[:]}, ctx, xnet.TCPDestination(xnet.ParseAddress("127.0.0.1"), xnet.Port(443)))
	if err != nil {
		t.Fatalf("REALITY 握手：%v", err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	// 一个正常的 HTTP 请求：AnyTLS 认证读不出合法口令，交给中性页面接住。
	if _, err := client.Write([]byte("GET / HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n" + strings.Repeat("x", 64))); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("没收到中性页面：%v；服务端错误=%v", err, errs())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("状态码 = %d，期望中性 404", resp.StatusCode)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		joined := strings.Join(errs(), "\n")
		if strings.Contains(joined, "authentication failed") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("认证失败没有进观测链：%q", joined)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 没有 REALITY 参数的探测者连不进 AnyTLS：握手转给 dest，拿到的是 dest 的真实证书。
func TestAnyTLSRealityStrangerSeesDestCertificate(t *testing.T) {
	_, port, _, _, _, _ := startAnyTLSReality(t)
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	probe := tls.Client(conn, &tls.Config{ServerName: "example.com", InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}}) //nolint:gosec -- 测试证书。
	if err := probe.Handshake(); err != nil {
		t.Fatalf("探测者的普通 TLS 握手应由 dest 接住：%v", err)
	}
	if len(probe.ConnectionState().PeerCertificates) == 0 {
		t.Fatal("没拿到证书")
	}
}

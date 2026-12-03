//go:build interop_mihomo

package kernel

// This opt-in test runs the official Mihomo binary as an independent VLESS
// client. It is deliberately excluded from normal builds and never becomes a
// production dependency of Pandora NativeCore.

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/google/uuid"
	M "github.com/sagernet/sing/common/metadata"
)

// REALITY + XHTTP/H3 第三方互操作测试。
//
// 历史说明：早期生态中没有任何第三方客户端支持 REALITY over H3
// （xray 的 REALITY 只挂在 h1/h2 分支、sing-box 只有 TCP REALITY、
// 老版 Mihomo 连 XHTTP 出站都没有），因此本测试曾无条件跳过。
//
// Mihomo v1.19.24（2026-04）起已支持 xhttp 客户端 h3 模式
// （MetaCubeX/mihomo PR #2686 "feat: add h3 mode support for xhttp client"），
// 因此只要提供 MIHOMO_BIN（≥v1.19.24）即可真正验证
// REALITY + XHTTP/H3 与独立第三方客户端的互操作，不再无条件跳过。
func TestExternalMihomoVLESSXHTTPRealityH3Interop(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("MIHOMO_BIN"))
	if bin == "" {
		t.Skip("set MIHOMO_BIN to an independently downloaded and hash-verified Mihomo binary")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("MIHOMO_BIN: %v", err)
	}
	requireExternalBinarySHA256(t, bin, "MIHOMO_SHA256")

	upstream := startEchoUpstream(t)
	readyProbe := startEchoUpstream(t)

	decoyRaw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer decoyRaw.Close()
	decoyTLS := tls.NewListener(decoyRaw, testXHTTPServerTLSConfig(t))
	defer decoyTLS.Close()
	go func() {
		for {
			conn, acceptErr := decoyTLS.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()

	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	shortID := "0908070605040302"
	serverPort := reserveMihomoUDPPort(t)
	mixedPort := reserveTCPPort(t)
	u := uuid.New()
	spec := InboundSpec{Config: core.InboundConfig{
		Tag: "external-mihomo-reality-h3", Protocol: "vless", Listen: "127.0.0.1", Port: serverPort,
		Raw: map[string]any{
			"network": "xhttp-h3", "security": "reality", "path": "/xhttp", "mode": "stream-one",
			"dest": decoyRaw.Addr().String(), "server_names": []any{"example.com"},
			"private_key": base64.RawURLEncoding.EncodeToString(key.Bytes()), "short_ids": []any{shortID},
		},
	}}
	adapterValue, err := newVLESSAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	adapter := adapterValue.(*vlessAdapter)
	if err := adapter.Validate(spec); err != nil {
		t.Fatal(err)
	}
	if err := adapter.AddUsers([]core.User{{ID: 7301, UUID: u.String()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: &vlessTestPlane{target: M.SocksaddrFromNet(upstream).Unwrap()}}); err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()

	config := fmt.Sprintf(`mixed-port: %d
allow-lan: false
mode: rule
log-level: debug
proxies:
  - name: pandora
    type: vless
    server: 127.0.0.1
    port: %d
    uuid: "%s"
    udp: false
    tls: true
    alpn:
      - h3
    servername: example.com
    client-fingerprint: chrome
    reality-opts:
      public-key: "%s"
      short-id: "%s"
    network: xhttp
    xhttp-opts:
      path: /xhttp
      host: example.com
      mode: stream-one
proxy-groups:
  - name: pandora-group
    type: select
    proxies:
      - pandora
rules:
  - AND,((NETWORK,TCP),(DST-PORT,%d)),DIRECT
  - MATCH,pandora-group
`, mixedPort, serverPort, u.String(), base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), shortID,
		readyProbe.Port)
	configPath := filepath.Join(t.TempDir(), "mihomo.yaml")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	clientCtx, clientCancel := context.WithCancel(context.Background())
	defer clientCancel()
	cmd := exec.CommandContext(clientCtx, bin, "-f", configPath)
	logFile, err := os.Create(filepath.Join(t.TempDir(), "mihomo.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		clientCancel()
		_ = cmd.Wait()
	}()

	waitMihomoReady(t, mixedPort, readyProbe, logFile.Name())
	conn, err := mihomoSOCKSConnect(mixedPort, upstream)
	if err != nil {
		contents, _ := os.ReadFile(logFile.Name())
		t.Fatalf("Mihomo SOCKS connect: %v; log=%s", err, contents)
	}
	defer conn.Close()
	payload := []byte("external-mihomo-reality-h3")
	if _, err := conn.Write(payload); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		contents, _ := os.ReadFile(logFile.Name())
		if bytes.Contains(contents, []byte("xhttp HTTP/3 does not support REALITY")) {
			t.Skipf("Mihomo v1.19.29 explicitly rejects REALITY+XHTTP/H3: %s", contents)
		}
		t.Fatalf("Mihomo response: %v; log=%s", err, contents)
	}
	if string(got) != string(payload) {
		t.Fatalf("Mihomo echo=%q", got)
	}
}

func reserveMihomoUDPPort(t *testing.T) int {
	t.Helper()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	return packet.LocalAddr().(*net.UDPAddr).Port
}

// waitMihomoReady 等 Mihomo 真正放行连接。
// Mihomo 先开 mixed 口，配置全部应用完才放行连接（executor.ApplyConfig 末尾的 tunnel.OnRunning）。
// 这之间进来的连接握完 SOCKS 就被关掉，不拨出站、也不写日志，会被误判成协议不通。
// 所以配置的 rules 要以「AND,((NETWORK,TCP),(DST-PORT,<probe 端口>)),DIRECT」开头，这里经它连本地回声口，回得来才算就绪。
// 只放行 TCP：探针端口与用例里 UDP 目标的端口号碰巧相同时，那份 UDP 流量也不会绕开被测的 pdnd 走直连。
func waitMihomoReady(t *testing.T, mixedPort int, probe *net.TCPAddr, logPath string) {
	t.Helper()
	probeOnce := func() error {
		conn, err := mihomoSOCKSConnect(mixedPort, probe)
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err := conn.Write([]byte("ready")); err != nil {
			return err
		}
		echo := make([]byte, len("ready"))
		_, err = io.ReadFull(conn, echo)
		return err
	}
	for deadline := time.Now().Add(8 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		err := probeOnce()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			contents, _ := os.ReadFile(logPath)
			t.Fatalf("Mihomo not ready: %v; log=%s", err, contents)
		}
	}
}

// mihomoSOCKSConnect 拨 Mihomo 的 mixed 口，走完 SOCKS5 握手与 CONNECT，返回已连到 target 的连接。
// 拨出的连接是局部变量而不是命名返回值：出错时 return nil 会先把命名返回值置空，延迟关闭再去关它就是空指针 panic，
// waitMihomoReady 在 Mihomo 未就绪、握手被关时就该重试，不能 panic。
func mihomoSOCKSConnect(mixedPort int, target *net.TCPAddr) (_ net.Conn, err error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", itoa(mixedPort)), 250*time.Millisecond)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		return nil, err
	}
	methodReply := make([]byte, 2)
	if _, err := io.ReadFull(conn, methodReply); err != nil {
		return nil, err
	}
	if methodReply[0] != 5 || methodReply[1] != 0 {
		return nil, fmt.Errorf("SOCKS method reply=%v", methodReply)
	}
	request := []byte{5, 1, 0, 1}
	request = append(request, target.IP.To4()...)
	request = append(request, byte(target.Port>>8), byte(target.Port))
	if _, err := conn.Write(request); err != nil {
		return nil, err
	}
	reply := make([]byte, 10)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return nil, err
	}
	if reply[1] != 0 {
		return nil, fmt.Errorf("SOCKS connect reply=%v", reply)
	}
	return conn, nil
}

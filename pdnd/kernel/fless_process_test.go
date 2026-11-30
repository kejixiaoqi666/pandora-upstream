package kernel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/transport/reality"
	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

type flessProcessReport struct {
	Traffic []core.UserTraffic `json:"traffic"`
	Live    int                `json:"live"`
	Devices int                `json:"devices"`
}

func TestFlessNativeOwnerProcessHelper(t *testing.T) {
	if os.Getenv("PANDORA_NATIVE_FLESS_HELPER") != "1" {
		t.Skip("仅由双进程验收启动")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	input := json.NewDecoder(os.Stdin)
	var raw map[string]any
	if input.Decode(&raw) != nil {
		t.Fatal("子进程配置无效")
	}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
	cfg, err := ParseRealityServerConfig(raw)
	if err != nil {
		t.Fatal("子进程REALITY配置无效")
	}
	listener, err := reality.Listen("tcp", "127.0.0.1:0", cfg, nil, realityHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	value, err := newFlessAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*flessAdapter)
	defer a.Close()
	if err := a.AddUsers([]core.User{{ID: 9901, UUID: "public-native-process-fixture"}, {ID: 9902, UUID: "public-native-udp-fixture"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.startOn(ctx, spec, AdapterHooks{DataPlane: flessLivePlane{}}, listener); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	for {
		var command string
		if input.Decode(&command) != nil {
			t.Error("缺少子进程结束命令")
			break
		}
		if command == "stop" {
			break
		}
		if command != "revoke-udp" {
			t.Error("未知子进程命令")
			break
		}
		if err := a.DelUsers([]string{"public-native-udp-fixture"}); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode("revoked"); err != nil {
			t.Fatal(err)
		}
	}
	_ = a.Close()
	traffic, err := a.SnapshotTraffic()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(flessProcessReport{Traffic: traffic, Live: liveSessionsOf(a), Devices: len(a.OnlineIPs())}); err != nil {
		t.Fatal(err)
	}
}

func TestFlessNativeSeparateProcesses(t *testing.T) {
	for _, carrier := range []string{"direct", "ftps", "webdav"} {
		t.Run(carrier, func(t *testing.T) { verifyFlessNativeProcesses(t, carrier) })
	}
}

func verifyFlessNativeProcesses(t *testing.T, carrier string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	decoy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer decoy.Close()
	go serveTestTLSDecoy(t, decoy)
	ownerRaw, ownerKey, _ := anyTLSRealityRaw(t, decoy.Addr().String())
	ownerConfig, entryConfig := flessRelayPKI(t, net.JoinHostPort("127.0.0.1", reserveTCPPortText(t)))
	ownerRaw["wire_version"], ownerRaw["carrier"], ownerRaw["topology"], ownerRaw["scope"], ownerRaw["relay"] = 1, carrier, "asymmetric", "01010101010101010101010101010101", ownerConfig
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestFlessNativeOwnerProcessHelper$", "-test.timeout=40s")
	cmd.Env = append(os.Environ(), "PANDORA_NATIVE_FLESS_HELPER=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		_ = stdin.Close()
		if !waited {
			cancel()
			_ = cmd.Wait()
		}
	}()
	encoder := json.NewEncoder(stdin)
	if err := encoder.Encode(ownerRaw); err != nil {
		t.Fatal("子进程配置发送失败")
	}
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		t.Fatal("owner子进程启动失败")
	}
	var ownerAddress string
	if json.Unmarshal(line, &ownerAddress) != nil {
		t.Fatal("owner就绪响应无效")
	}
	address, err := net.ResolveTCPAddr("tcp", ownerAddress)
	if err != nil || !address.IP.IsLoopback() || address.Port == 0 {
		t.Fatal("owner非回环临时端口")
	}

	entryRaw, entryKey, _ := anyTLSRealityRaw(t, decoy.Addr().String())
	entryRaw["wire_version"], entryRaw["carrier"], entryRaw["topology"], entryRaw["scope"], entryRaw["relay"] = 1, carrier, "asymmetric", ownerRaw["scope"], entryConfig
	entrySpec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: entryRaw}}
	entryTLS, err := ParseRealityServerConfig(entryRaw)
	if err != nil {
		t.Fatal(err)
	}
	entryListener, err := reality.Listen("tcp", "127.0.0.1:0", entryTLS, nil, realityHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer entryListener.Close()
	value, err := newFlessAdapter(entrySpec)
	if err != nil {
		t.Fatal(err)
	}
	entry := value.(*flessAdapter)
	defer entry.Close()
	entry.relayDialer.ControlContext = nil // 测试里的 owner 在回环地址上
	if err := entry.startOn(ctx, entrySpec, AdapterHooks{DataPlane: flessRejectPlane{t}}, entryListener); err != nil {
		t.Fatal(err)
	}
	dialer := flessEndpointDialer{flessLoopDialer: flessLoopDialer{ownerAddress}, down: entryListener.Addr().String()}
	settings := map[string]any{"server": "node.example.test", "server_port": 443, "server_name": "example.com", "public_key": base64.RawURLEncoding.EncodeToString(ownerKey.PublicKey().Bytes()), "short_id": "0908070605040302", "password": "public-native-process-fixture", "carrier": carrier, "wire_version": 1, "topology": "asymmetric", "scope": ownerRaw["scope"], "user_id": 9901, "fragment": true,
		"downlink": map[string]any{"server": "down.example.test", "server_port": 443, "server_name": "example.com", "public_key": base64.RawURLEncoding.EncodeToString(entryKey.PublicKey().Bytes()), "short_id": "0908070605040302", "carrier": carrier, "fragment": true}}
	// 使用真实TCP目标与半关闭应答，每条会话迁移前后各传固定应用字节。
	const count = 16
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	targetDone := make(chan error, count)
	acceptDone := make(chan int, 1)
	go func() {
		n := 0
		for {
			conn, err := target.Accept()
			if err != nil {
				acceptDone <- n
				return
			}
			n++
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
				_, err := io.Copy(conn, conn)
				if err == nil {
					err = conn.(*net.TCPConn).CloseWrite()
				}
				targetDone <- err
			}()
		}
	}()
	clients := make([]outbound.Outbound, count)
	conns := make([]net.Conn, count)
	defer func() {
		for i, client := range clients {
			if conns[i] != nil {
				_ = conns[i].Close()
			}
			if client != nil {
				_ = client.Close()
			}
		}
	}()
	for i := range count {
		clients[i], err = outbound.New(outbound.Options{Type: "fless", Tag: "process", Settings: settings, Dialer: dialer})
		if err != nil {
			t.Fatal(err)
		}
		conns[i], err = clients[i].DialTCP(ctx, M.ParseSocksaddr(target.Addr().String()))
		if err != nil {
			t.Fatal(err)
		}
		_ = conns[i].SetDeadline(time.Now().Add(20 * time.Second))
	}
	done := make(chan error, count)
	for i := range count {
		go func() {
			done <- func() error {
				payload := bytes.Repeat([]byte(fmt.Sprintf("native-%02d/", i)), 2048)
				for round := range 2 {
					if round > 0 {
						if err := clients[i].(interface{ MigrateDownlink(context.Context) error }).MigrateDownlink(ctx); err != nil {
							return err
						}
					}
					if _, err := conns[i].Write(payload); err != nil {
						return err
					}
					got := make([]byte, len(payload))
					if _, err := io.ReadFull(conns[i], got); err != nil {
						return err
					}
					if !bytes.Equal(got, payload) {
						return io.ErrUnexpectedEOF
					}
				}
				if err := conns[i].(interface{ CloseWrite() error }).CloseWrite(); err != nil {
					return err
				}
				if _, err := io.Copy(io.Discard, conns[i]); err != nil {
					return err
				}
				// 双向 FIN 后服务端会发子流 FIN，先到时本地 Close 返回 net.ErrClosed，属正常收尾。
				if err := conns[i].Close(); err != nil && !errors.Is(err, net.ErrClosed) {
					return err
				}
				return nil
			}()
		}()
	}
	for range count {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	for _, client := range clients {
		_ = client.Close()
	}
	for range count {
		if err := <-targetDone; err != nil {
			t.Error(err)
		}
	}
	_ = target.Close()
	if got := <-acceptDone; got != count {
		t.Fatalf("双进程目标连接数=%d", got)
	}
	udpBytes := verifyFlessProcessUDP(t, ctx, settings, dialer, func() {
		if err := encoder.Encode("revoke-udp"); err != nil {
			t.Fatal(err)
		}
		line, err := reader.ReadBytes('\n')
		var status string
		if err != nil || json.Unmarshal(line, &status) != nil || status != "revoked" {
			t.Fatal("owner未确认UDP用户撤销")
		}
	})
	_ = entry.Close()
	traffic, err := entry.SnapshotTraffic()
	if err != nil || len(traffic) != 0 || liveSessionsOf(entry) != 0 || len(entry.OnlineIPs()) != 0 {
		t.Fatal("入口错误计量或遗留会话")
	}
	if err := encoder.Encode("stop"); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	line, err = reader.ReadBytes('\n')
	if err != nil {
		t.Fatal("owner未回报结束状态")
	}
	var result flessProcessReport
	if json.Unmarshal(line, &result) != nil {
		t.Fatal("owner结束状态无效")
	}
	_, _ = io.Copy(io.Discard, reader)
	err = cmd.Wait()
	waited = true
	if err != nil {
		t.Fatalf("owner子进程=%v，日志=%s", err, stderr.String())
	}
	const want = int64(count * 2 * 2048 * len("native-00/"))
	if result.Live != 0 || result.Devices != 0 || len(result.Traffic) != 2 {
		t.Fatalf("owner计量或清理不符：%+v", result)
	}
	for _, traffic := range result.Traffic {
		expected := want
		if traffic.ID == 9902 {
			expected = udpBytes
		} else if traffic.ID != 9901 {
			t.Fatal("owner出现意外用户计量")
		}
		if traffic.Upload != expected || traffic.Download != expected {
			t.Fatalf("owner用户%d计量=%d/%d，期望%d", traffic.ID, traffic.Upload, traffic.Download, expected)
		}
	}
}

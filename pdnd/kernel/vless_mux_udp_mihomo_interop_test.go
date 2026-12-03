//go:build interop_mihomo

package kernel

import (
	"context"
	"encoding/binary"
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
)

// 官方 Mihomo 客户端（vless、packet-encoding xudp）经 SOCKS5 UDP 走 pdnd 的 VLESS mux UDP 子流：
// 一个请求三个回包必须全到（旧实现第二个回包起丢），多个目标、多个包各自往返。
// 需要 MIHOMO_BIN 与 MIHOMO_SHA256，缺省不跑；跳过不算互通通过。
func TestExternalMihomoVLESSXUDPInterop(t *testing.T) {
	bin := strings.TrimSpace(os.Getenv("MIHOMO_BIN"))
	if bin == "" {
		t.Skip("设置 MIHOMO_BIN 指向自行下载并核对过哈希的 Mihomo 二进制")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("MIHOMO_BIN: %v", err)
	}
	requireExternalBinarySHA256(t, bin, "MIHOMO_SHA256")

	const replies = 3
	echoes := make([]*net.UDPConn, 2)
	for i := range echoes {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		echoes[i] = c
		defer c.Close()
		go func() {
			buf := make([]byte, 2048)
			for {
				n, addr, err := c.ReadFromUDP(buf)
				if err != nil {
					return
				}
				for k := 0; k < replies; k++ {
					_, _ = c.WriteToUDP(buf[:n], addr)
				}
			}
		}()
	}

	readyProbe := startEchoUpstream(t)
	serverPort := reserveTCPPort(t)
	mixedPort := reserveTCPPort(t)
	secret := uuid.New().String()
	spec := InboundSpec{Config: core.InboundConfig{
		Tag: "external-mihomo-vless-xudp", Protocol: "vless",
		Listen: "127.0.0.1", Port: serverPort, Raw: map[string]any{},
	}}
	adapter, err := newVLESSAdapter(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Validate(spec); err != nil {
		t.Fatal(err)
	}
	if err := adapter.AddUsers([]core.User{{ID: 7402, UUID: secret}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: interopDialPlane{}}); err != nil {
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
    udp: true
    packet-encoding: xudp
proxy-groups:
  - name: pandora-group
    type: select
    proxies:
      - pandora
rules:
  - AND,((NETWORK,TCP),(DST-PORT,%d)),DIRECT
  - MATCH,pandora-group
`, mixedPort, serverPort, secret, readyProbe.Port)
	configPath := filepath.Join(t.TempDir(), "mihomo.yaml")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	clientCtx, clientCancel := context.WithCancel(context.Background())
	defer clientCancel()
	cmd := exec.CommandContext(clientCtx, bin, "-d", t.TempDir(), "-f", configPath)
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
	fail := func(format string, args ...any) {
		time.Sleep(300 * time.Millisecond)
		contents, _ := os.ReadFile(logFile.Name())
		t.Fatalf(format+"\n客户端日志=%s", append(args, contents)...)
	}

	// mixed 口通了不等于 Mihomo 放行流量：tunnel.OnRunning 之前进来的 UDP 包被它直接丢掉、不写日志，
	// 头一个包就收不到回包。先等经 DIRECT 规则的探针回得来（waitMihomoReady）。
	waitMihomoReady(t, mixedPort, readyProbe, logFile.Name())
	control, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", itoa(mixedPort)), time.Second)
	if err != nil {
		t.Fatalf("连不上 Mihomo 的 mixed 端口：%v", err)
	}
	defer control.Close()
	_ = control.SetDeadline(time.Now().Add(30 * time.Second))

	// SOCKS5 UDP ASSOCIATE
	if _, err := control.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	var greeting [2]byte
	if _, err := io.ReadFull(control, greeting[:]); err != nil {
		fail("SOCKS 问候失败：%v", err)
	}
	if _, err := control.Write([]byte{0x05, 0x03, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	var reply [10]byte
	if _, err := io.ReadFull(control, reply[:]); err != nil || reply[1] != 0 {
		fail("UDP ASSOCIATE 失败：%v reply=%v", err, reply)
	}
	relay := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(binary.BigEndian.Uint16(reply[8:10]))}
	client, err := net.DialUDP("udp4", nil, relay)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	wrap := func(dest *net.UDPAddr, payload []byte) []byte {
		frame := []byte{0, 0, 0, 0x01}
		frame = append(frame, dest.IP.To4()...)
		frame = append(frame, byte(dest.Port>>8), byte(dest.Port))
		return append(frame, payload...)
	}
	// 每个目标发若干轮：每轮三个回包都要到，且来源端口对得上。
	for round := 0; round < 5; round++ {
		for i, echo := range echoes {
			dest := echo.LocalAddr().(*net.UDPAddr)
			want := fmt.Sprintf("xudp-%d-%d", i, round)
			if _, err := client.Write(wrap(dest, []byte(want))); err != nil {
				t.Fatal(err)
			}
			for k := 0; k < replies; k++ {
				_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
				buf := make([]byte, 2048)
				n, err := client.Read(buf)
				if err != nil {
					fail("目标 %d 第 %d 轮第 %d 个回包没收到：%v", i, round, k+1, err)
				}
				if n < 10 || binary.BigEndian.Uint16(buf[8:10]) != uint16(dest.Port) || string(buf[10:n]) != want {
					fail("目标 %d 第 %d 轮第 %d 个回包不对：来源端口=%d 内容=%q", i, round, k+1, binary.BigEndian.Uint16(buf[8:10]), buf[10:n])
				}
			}
		}
	}
}

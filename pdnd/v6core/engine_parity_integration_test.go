//go:build linux

package v6core

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	stls "github.com/aegispanel/nodeagent/internal/nativewire/shadowtls"
	"github.com/google/uuid"
	"github.com/sagernet/sing-shadowsocks/shadowaead"
	"github.com/sagernet/sing-shadowsocks/shadowaead_2022"
	vmess "github.com/sagernet/sing-vmess"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	"golang.org/x/net/proxy"
)

func TestRoutingHashChanges(t *testing.T) {
	cfg := &core.InboundConfig{Protocol: "socks", Port: 1080}
	direct, err := TranslateInbound(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := TranslateInbound(cfg, &core.Routing{Final: "block"})
	if err != nil {
		t.Fatal(err)
	}
	if direct.ConfigHash == blocked.ConfigHash {
		t.Fatal("routing change missed")
	}
}

// 只在隔离的回环测试中允许访问本地回显服务，所有参数和文件仍由 Engine 生成。
func TestParityLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PANDORA_V6_TEST_BIN")) == "" {
		t.Skip("未设置 PANDORA_V6_TEST_BIN，跳过真核测试")
	}
	wrapper := filepath.Join(t.TempDir(), "loopback")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$PANDORA_V6_TEST_BIN\" --allow-private \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	echo, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _ = c.SetDeadline(time.Now().Add(5 * time.Second)); _, _ = io.Copy(c, c) }()
		}
	}()
	decoy := httptest.NewTLSServer(nil)
	defer decoy.Close()
	for _, proto := range []string{"vmess", "shadowtls", "shadowsocks", "socks", "http", "routing"} {
		t.Run(proto, func(t *testing.T) {
			cfg := &core.InboundConfig{Tag: "live", Protocol: proto, Listen: "127.0.0.1", Port: testPort(t), Raw: map[string]any{}}
			outer := uuid.NewString()
			serverKey := uuid.New()
			var routing *core.Routing
			var relayHits atomic.Int32
			relayUser, relayPass := uuid.NewString(), uuid.NewString()
			switch proto {
			case "shadowsocks":
				cfg.Raw["method"] = "aes-128-gcm"
			case "shadowtls":
				cfg.Raw = map[string]any{"version": 3, "server": decoy.Listener.Addr().String(), "password": outer, "method": "2022-blake3-aes-128-gcm", "server_psk": base64.StdEncoding.EncodeToString(serverKey[:])}
			case "routing":
				cfg.Protocol = "socks"
				settings := parityRelay(t, relayUser, relayPass, &relayHits)
				matcher := map[string]any{"network": []any{"tcp"}}
				cfg.Raw = map[string]any{
					"final":     "block",
					"outbounds": []any{map[string]any{"type": "http", "tag": "local", "settings": settings}},
					"routes":    []any{map[string]any{"outbound": "local", "matcher": matcher}},
				}
				routing = &core.Routing{Outbounds: []core.Outbound{{Tag: "local", Type: "http", Settings: settings}}, Routes: []core.Route{{OutboundTag: "local", Matcher: matcher}}, Final: "block"}
			}
			var logs bytes.Buffer
			engine := NewEngine(Options{BinPath: wrapper, StateDir: t.TempDir(), Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
			if err := engine.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			first, next := uuid.NewString(), uuid.NewString()
			secrets := []string{first, next, outer, relayUser, relayPass, base64.StdEncoding.EncodeToString([]byte(relayUser + ":" + relayPass)), base64.StdEncoding.EncodeToString(serverKey[:])}
			var pid int
			defer func() {
				if err := engine.Close(); err != nil {
					t.Error(err)
				}
				if pid > 0 && syscall.Kill(pid, 0) != syscall.ESRCH {
					t.Error("child still running")
				}
				for _, v := range secrets {
					if strings.Contains(logs.String(), v) {
						t.Fatal("credential in logs")
					}
				}
			}()
			if err := engine.ApplyInboundWithUsers(cfg, routing, []core.User{{ID: 7, UUID: first}}); err != nil {
				t.Fatal(err)
			}
			engine.mu.Lock()
			state := engine.inbounds[cfg.Tag]
			pid = state.process.cmd.Process.Pid
			dir := state.dir
			files := state.spec.SecretFiles
			engine.mu.Unlock()
			for _, f := range append([]SecretFile{{Name: "users.tab"}}, files...) {
				info, err := os.Stat(filepath.Join(dir, f.Name))
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("secret file mode")
				}
			}
			argv, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range secrets {
				if bytes.Contains(argv, []byte(v)) {
					t.Fatal("credential in argv")
				}
			}
			check := func(id string, want bool) {
				t.Helper()
				addr := net.JoinHostPort(cfg.Listen, strconv.Itoa(cfg.Port))
				err := parityExchange(t, cfg.Protocol, addr, echo.Addr().String(), id, outer, serverKey)
				if want && err != nil {
					t.Fatalf("forward: %v", err)
				}
				if !want && err == nil {
					t.Fatal("unauthorized forward")
				}
			}
			check(first, true)
			if proto == "shadowtls" {
				addr := net.JoinHostPort(cfg.Listen, strconv.Itoa(cfg.Port))
				if parityExchange(t, proto, addr, echo.Addr().String(), first, uuid.NewString(), serverKey) == nil {
					t.Fatal("wrong outer password accepted")
				}
			}
			check(next, false)
			if err := engine.UpsertUsers(cfg.Tag, []core.User{{ID: 7, UUID: next}}); err != nil {
				t.Fatal(err)
			}
			check(next, true)
			check(first, false)
			if routing != nil {
				if relayHits.Load() != 2 {
					t.Fatal("authenticated relay missed")
				}
				if err := engine.SetRouting(cfg.Tag, &core.Routing{Final: "unknown"}); err == nil {
					t.Fatal("invalid route accepted")
				}
				check(next, true)
				if err := engine.SetRouting(cfg.Tag, &core.Routing{Final: "block"}); err != nil {
					t.Fatal(err)
				}
				check(next, false)
				if err := engine.SetRouting(cfg.Tag, nil); err != nil {
					t.Fatal(err)
				}
				check(next, true)
			}
			engine.mu.Lock()
			same := state.process != nil && state.process.cmd.Process.Pid == pid
			engine.mu.Unlock()
			if !same {
				t.Fatal("unexpected restart")
			}
		})
	}
}

func parityExchange(t *testing.T, proto, addr, target, id, outer string, key uuid.UUID) error {
	d := &net.Dialer{Timeout: 3 * time.Second}
	var c net.Conn
	var err error
	if proto == "socks" {
		dial, err := proxy.SOCKS5("tcp", addr, &proxy.Auth{User: id, Password: id}, d)
		if err != nil {
			return err
		}
		c, err = dial.Dial("tcp", target)
		if err != nil {
			return err
		}
	} else {
		c, err = d.Dial("tcp", addr)
		if err != nil {
			return err
		}
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		return err
	}
	dest := M.ParseSocksaddr(target)
	switch proto {
	case "vmess":
		client, err := vmess.NewClient(id, "aes-128-gcm", 0)
		if err != nil {
			return err
		}
		c = client.DialEarlyConn(c, dest)
	case "shadowsocks":
		method, err := shadowaead.New("aes-128-gcm", nil, id)
		if err != nil {
			return err
		}
		c = method.DialEarlyConn(c, dest)
	case "shadowtls":
		config := &tls.Config{ServerName: "localhost", MinVersion: tls.VersionTLS13, InsecureSkipVerify: true} //nolint:gosec -- 回环自签证书。
		client, err := stls.NewClient(stls.ClientConfig{Version: 3, Password: outer, StrictMode: false, TLSHandshake: stls.DefaultTLSHandshakeFunc(outer, config), Logger: logger.NOP()})
		if err != nil {
			return err
		}
		wrapped, err := client.DialContextConn(t.Context(), c)
		if err != nil {
			return err
		}
		sum := sha256.Sum256([]byte("pandora/ss2022/user-psk/v1\x00" + id))
		method, err := shadowaead_2022.New("2022-blake3-aes-128-gcm", [][]byte{key[:], sum[:16]}, time.Now)
		if err != nil {
			return err
		}
		c = method.DialEarlyConn(wrapped, dest)
	case "http":
		auth := base64.StdEncoding.EncodeToString([]byte(id + ":" + id))
		if _, err = fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", target, target, auth); err != nil {
			return err
		}
		reader := bufio.NewReader(c)
		line, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		if !strings.Contains(line, " 200 ") {
			return fmt.Errorf("CONNECT rejected")
		}
		for line != "\r\n" {
			line, err = reader.ReadString('\n')
			if err != nil {
				return err
			}
		}
	}
	payload := []byte("parity-loopback")
	if _, err = c.Write(payload); err != nil {
		return err
	}
	got := make([]byte, len(payload))
	if _, err = io.ReadFull(c, got); err != nil {
		return err
	}
	if !bytes.Equal(got, payload) {
		return fmt.Errorf("echo mismatch")
	}
	return nil
}

// CONNECT 端点只回显本次测试的流量。校验 Basic 后计数，防止直连误报通过。
func parityRelay(t *testing.T, user, password string, hits *atomic.Int32) map[string]any {
	t.Helper()
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Header.Get("Proxy-Authorization") != auth {
			w.WriteHeader(407)
			return
		}
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		hits.Add(1)
		if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		_, _ = io.Copy(c, rw.Reader)
	}))
	t.Cleanup(server.Close)
	return map[string]any{"server": "127.0.0.1", "server_port": server.Listener.Addr().(*net.TCPAddr).Port, "tls": false, "username": user, "password": password}
}

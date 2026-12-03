//go:build interop_mihomo

package kernel

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	"github.com/google/uuid"
	M "github.com/sagernet/sing/common/metadata"
)

// 最后一跳由测试数据面固定到不同的回声服务，用响应正文验证选中了哪条落地。
type mieruChainPlane struct {
	interopDialPlane
	target string
}

func (p mieruChainPlane) DialTCP(ctx context.Context, _ route.Meta, _ M.Socksaddr) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", p.target)
}

func TestMieruShared443TwoLandings(t *testing.T) {
	bin := os.Getenv("MIHOMO_BIN")
	if bin == "" {
		t.Skip("需要 Mihomo 制品")
	}
	requireExternalBinarySHA256(t, bin, "MIHOMO_SHA256")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	demo := os.Getenv("ANY_SNI_DEMO")
	if demo == "" {
		t.Skip("需要本机构建的 ANY SNI demo")
	}
	type lane struct {
		name, sni, outer, inner, pub string
		realityPort, mieruPort       int
	}
	lanes := []lane{{name: "landing-a", sni: "a.example.test"}, {name: "landing-b", sni: "b.example.test"}}
	routes := map[string]int{}
	start := func(protocol string, port int, raw map[string]any, secret string, plane DataPlane) {
		t.Helper()
		spec := InboundSpec{Config: core.InboundConfig{Tag: fmt.Sprintf("lab-%s-%d", protocol, port), Protocol: protocol, Listen: "127.0.0.1", Port: port, Raw: raw}}
		factory := newVLESSAdapter
		if protocol == "mieru" {
			factory = newMieruAdapter
		}
		a, e := factory(spec)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = a.Close() })
		if e = a.Validate(spec); e != nil {
			t.Fatal(e)
		}
		if e = a.AddUsers([]core.User{{ID: 1, UUID: secret}}); e != nil {
			t.Fatal(e)
		}
		if e = a.Start(ctx, spec, AdapterHooks{DataPlane: plane}); e != nil {
			t.Fatal(e)
		}
	}
	for i := range lanes {
		l := &lanes[i]
		l.outer = uuid.NewString()
		l.inner = uuid.NewString()
		response := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, l.name) }))
		t.Cleanup(response.Close)
		l.mieruPort = reserveTCPPort(t)
		start("mieru", l.mieruPort, map[string]any{"transport": "TCP"}, l.inner, mieruChainPlane{target: response.Listener.Addr().String()})
		l.realityPort = reserveTCPPort(t)
		raw := map[string]any{"security": "reality", "network": "tcp", "server_names": []string{l.sni}, "short_ids": []string{"0908070605040302"}}
		mihomoRealityPrepare(&l.pub)(t, raw, l.outer)
		start("vless", l.realityPort, raw, l.outer, interopDialPlane{})
		routes[l.sni] = l.realityPort
	}
	args := []string{"127.0.0.1:443"}
	for _, l := range lanes {
		args = append(args, fmt.Sprintf("%s=127.0.0.1:%d", l.sni, routes[l.sni]))
	}
	frontCtx, stopFront := context.WithCancel(ctx)
	front := exec.CommandContext(frontCtx, demo, args...)
	var frontLog bytes.Buffer
	front.Stdout, front.Stderr = &frontLog, &frontLog
	if err := front.Start(); err != nil {
		stopFront()
		t.Fatal(err)
	}
	defer func() {
		stopFront()
		_ = front.Wait()
		if t.Failed() {
			t.Log(frontLog.String())
		}
	}()
	for _, l := range lanes {
		t.Run(l.name, func(t *testing.T) {
			mixed := reserveTCPPort(t)
			dir := t.TempDir()
			cfg := fmt.Sprintf(`mixed-port: %d
bind-address: 127.0.0.1
allow-lan: false
mode: rule
log-level: debug
proxies:
  - {name: edge, type: vless, server: 127.0.0.1, port: 443, uuid: %q, tls: true, servername: %q, client-fingerprint: chrome, reality-opts: {public-key: %q, short-id: "0908070605040302"}}
  - {name: inner, type: mieru, server: 127.0.0.1, port: %d, transport: TCP, username: %q, password: %q, dialer-proxy: edge}
rules: ["MATCH,inner"]
`, mixed, l.outer, l.sni, l.pub, l.mieruPort, l.inner, l.inner)
			f := filepath.Join(dir, "mihomo.yaml")
			if e := os.WriteFile(f, []byte(cfg), 0600); e != nil {
				t.Fatal(e)
			}
			cctx, stop := context.WithCancel(ctx)
			defer stop()
			cmd := exec.CommandContext(cctx, bin, "-d", dir, "-f", f)
			var log bytes.Buffer
			cmd.Stdout = &log
			cmd.Stderr = &log
			if e := cmd.Start(); e != nil {
				t.Fatal(e)
			}
			defer func() {
				stop()
				_ = cmd.Wait()
				if t.Failed() {
					t.Log(log.String())
				}
			}()
			p, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", mixed))
			client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(p)}, Timeout: 4 * time.Second}
			for deadline := time.Now().Add(14 * time.Second); time.Now().Before(deadline); {
				res, e := client.Get("http://127.0.0.1:18080/landing")
				if e != nil {
					time.Sleep(200 * time.Millisecond)
					continue
				}
				body, e := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if e != nil || res.StatusCode != 200 || string(body) != l.name {
					t.Fatalf("落地响应不符：HTTP %d, %q, %v", res.StatusCode, body, e)
				}
				t.Logf("同一 127.0.0.1:443，SNI %s → %s", l.sni, body)
				return
			}
			t.Fatal("没有收到落地响应")
		})
	}
	if t.Failed() {
		return
	}
	t.Run("unknown-sni", func(t *testing.T) {
		// 在已验证可转发的同一监听上发送陌生 SNI；连不上或超时不算拒绝通过。
		conn, err := net.DialTimeout("tcp", "127.0.0.1:443", 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		client := tls.Client(conn, &tls.Config{ServerName: "unknown.example.test", MinVersion: tls.VersionTLS13})
		if err := client.Handshake(); !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("未知 SNI 应在握手时由入口断开，实际: %v", err)
		}
	})
}

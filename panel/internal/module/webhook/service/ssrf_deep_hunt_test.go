package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestPluginWebhookSSRFAndResourceBoundsDeepHunt 覆盖插件 webhook 出站安全边界：
// 1. 302 跳转到本机回环 / 云元数据 IP（169.254.169.254）不得跟随，且返回 302 不算 2xx 成功；
// 2. DNS 重绑定（拨号阶段解析为私有/回环/元数据/IPv4-mapped/NAT64/zone 地址）在 TCP dial Control 阶段拦截，且错误文案不泄露解析出的内网 IP；
// 3. 对端返回超大响应体（16 MiB）时读取严格封顶 64 KiB，不 OOM 且快速完成。
func TestPluginWebhookSSRFAndResourceBoundsDeepHunt(t *testing.T) {
	t.Run("RedirectToLoopbackAndMetadataNotFollowed", func(t *testing.T) {
		var internalHits atomic.Int64
		internalTrap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			internalHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer internalTrap.Close()

		for _, target := range []string{
			internalTrap.URL + "/internal-secret",
			"http://169.254.169.254/latest/meta-data/",
		} {
			redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target, http.StatusFound)
			}))
			client := newHTTPClient(true) // 允许连接本地测试 redirector，验证 CheckRedirect 绝不跟随跳转
			code, _, err := postSigned(context.Background(), client, redirector.URL, "order.paid", "del-redir",
				[]byte(`{"ok":true}`), "sec", 3*time.Second, time.Now())
			redirector.Close()
			if err != nil {
				t.Fatalf("redirect to %s unexpected err: %v", target, err)
			}
			if code != http.StatusFound {
				t.Fatalf("redirect to %s got HTTP %d, want 302 (not followed)", target, code)
			}
		}
		if internalHits.Load() != 0 {
			t.Fatalf("302 redirect followed to internal loopback trap (%d hits)", internalHits.Load())
		}
	})

	t.Run("DNSRebindingDialControlBlocksAllNonPublicWithoutIPLeak", func(t *testing.T) {
		blockedAddrs := []string{
			"127.0.0.1:8080",
			"169.254.169.254:80",
			"10.0.0.1:443",
			"172.16.0.1:443",
			"192.168.1.1:443",
			"100.64.0.1:443",
			"[::1]:443",
			"[::ffff:127.0.0.1]:443",
			"[::ffff:169.254.169.254]:80",
			"[fc00::1]:443",
			"[fe80::1]:443",
			"[64:ff9b::127.0.0.1]:443",
			"[::%lo0]:443",
		}
		for _, addr := range blockedAddrs {
			err := checkDialAddr(addr)
			if err == nil {
				t.Fatalf("checkDialAddr(%q) allowed non-public address", addr)
			}
			var be *blockedAddrError
			if !errors.As(err, &be) {
				t.Fatalf("checkDialAddr(%q) err=%T, want *blockedAddrError", addr, err)
			}
			if strings.Contains(err.Error(), "127.") || strings.Contains(err.Error(), "169.254") ||
				strings.Contains(err.Error(), "10.0.") || strings.Contains(err.Error(), "::1") {
				t.Fatalf("error message leaked internal IP: %q", err.Error())
			}
		}

		// 模拟 DNS 重绑定后的真实拨号：allowPrivate=false 的客户端直连本地 httptest（127.0.0.1）必须被 dialer.Control 拦截
		var trapHits atomic.Int64
		localTrap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			trapHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer localTrap.Close()

		strictClient := newHTTPClient(false)
		_, _, err := postSigned(context.Background(), strictClient, localTrap.URL, "order.paid", "del-rebind",
			[]byte(`{}`), "sec", 3*time.Second, time.Now())
		if err == nil {
			t.Fatalf("strictClient connected to loopback %s", localTrap.URL)
		}
		var be *blockedAddrError
		if !errors.As(err, &be) {
			t.Fatalf("expected *blockedAddrError, got %T: %v", err, err)
		}
		if strings.Contains(err.Error(), "127.0.0.1") {
			t.Fatalf("strictClient error leaked 127.0.0.1: %q", err.Error())
		}
		if trapHits.Load() != 0 {
			t.Fatalf("localTrap received %d request(s) despite dialer.Control", trapHits.Load())
		}
	})

	t.Run("OversizedResponseBodyBounded", func(t *testing.T) {
		const bigSize = 16 << 20 // 16 MiB
		var bytesWritten atomic.Int64
		chunk := bytes.Repeat([]byte("A"), 32<<10)
		bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			for written := 0; written < bigSize; written += len(chunk) {
				n, err := w.Write(chunk)
				bytesWritten.Add(int64(n))
				if err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
			}
		}))
		defer bigSrv.Close()

		client := newHTTPClient(true)
		start := time.Now()
		code, _, err := postSigned(context.Background(), client, bigSrv.URL, "order.paid", "del-big",
			[]byte(`{"x":1}`), "sec", 5*time.Second, time.Now())
		if err != nil {
			t.Fatalf("oversized response err: %v", err)
		}
		if code != http.StatusOK {
			t.Fatalf("oversized response HTTP %d, want 200", code)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("oversized response took too long: %v", time.Since(start))
		}
		// 服务端由于客户端只读 64 KiB 即 Close，不应完整写出 16 MiB（考虑内核 TCP buffer 留足余量）
		if bytesWritten.Load() >= bigSize {
			t.Fatalf("server wrote entire %d bytes; client may have read unbounded body", bytesWritten.Load())
		}
	})
}

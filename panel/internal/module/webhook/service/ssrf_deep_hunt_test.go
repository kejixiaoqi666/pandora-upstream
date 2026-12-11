package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestPluginWebhookSSRFAndResourceBoundsDeepHunt 是 PR #196 引入修复的配套回归（2a6a119e7）：
// DNS 重绑定（拨号阶段解析为私有/回环/元数据/IPv4-mapped/NAT64/zone 地址）在 TCP dial Control 阶段拦截，且错误文案不泄露解析出的内网 IP。
func TestPluginWebhookSSRFAndResourceBoundsDeepHunt(t *testing.T) {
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

}

package kernel

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/aegispanel/nodeagent/core"
)

// loadInboundTLSConfig is the shared native TCP TLS boundary. It deliberately
// keeps TLS outside protocol framing: the protocol adapter receives a normal
// net.Conn after the handshake, so no wrapper bytes or non-standard markers
// are introduced into VLESS/Trojan traffic.
//
// 证书经 GetCertificate 取（inboundCertificate）：file 读 cert_path / key_path，acme 向 src 取；
// acme 的证书还没申请到时返回 *core.CertPendingError。各协议 Start 用，Validate 用 validateInboundTLSConfig。
func loadInboundTLSConfig(raw map[string]any, hooks AdapterHooks) (*tls.Config, bool, error) {
	enabled, ok := raw["tls"].(bool)
	if !ok || !enabled {
		return nil, false, nil
	}
	getCert, err := inboundCertificate(raw, hooks)
	if err != nil {
		return nil, false, fmt.Errorf("native TLS %w", err)
	}
	cfg := &tls.Config{GetCertificate: getCert, MinVersion: tls.VersionTLS12}
	if err := applyInboundECH(cfg, raw); err != nil {
		return nil, false, fmt.Errorf("native TLS ECH: %w", err)
	}
	return cfg, true, nil
}

// validateInboundTLSConfig 是 loadInboundTLSConfig 的校验版（各协议 Validate 用，跑在拆旧入站之前）：
// file 照旧整份加载一遍（证书读不出来就不拆旧的）；acme 只核形状与 ECH 密钥，不要求证书已经申请到
// （没有证书由 Start 报 cert_pending）。
func validateInboundTLSConfig(raw map[string]any) error {
	enabled, ok := raw["tls"].(bool)
	if !ok || !enabled {
		return nil
	}
	if core.InboundCertMode(raw) != core.CertModeACME {
		_, _, err := loadInboundTLSConfig(raw, AdapterHooks{})
		return err
	}
	if err := checkInboundCertificate(raw); err != nil {
		return fmt.Errorf("native TLS %w", err)
	}
	if _, err := inboundECHKeys(raw); err != nil {
		return fmt.Errorf("native TLS ECH: %w", err)
	}
	return nil
}

// ============================================================
//  限时握手
// ============================================================

// inboundHandshakeTimeout 是入站握手（TLS、ShadowTLS 伪装握手、HTTP 承载的
// 请求头）的上限，与各协议读请求头的 10 秒同一口径。正常客户端一两个 RTT
// 就完成；不设上限的话，只建 TCP 不说话的扫描器会一直占着 goroutine 和 fd，
// 攒够了就是 EMFILE。
//
// 是变量只为让测试调小（生产不改它，恒为 10 秒）；测试要在起入站之前改、结束后还原。
var inboundHandshakeTimeout = 10 * time.Second

// withHandshakeDeadline 给 conn 挂上 timeout 的读写截止时间再跑 handshake，
// 成功后清掉截止时间；失败时原样返回错误，由调用方关连接、上报。
//
// 同一来源同时握手的连接数有上限（defaultSourceGuard）；超限返回 errSourceThrottled。
// L3 来源在握手前先被固定延迟（有名额上限）。握手失败的信号由调用方经连接错误漏斗上报。
func withHandshakeDeadline(conn net.Conn, timeout time.Duration, handshake func() error) error {
	var slot guardSlot
	if !defaultSourceGuard.acquireHandshake(conn.RemoteAddr(), &slot) {
		return errSourceThrottled
	}
	defer slot.release()
	var tp guardSlot
	if d := defaultSourceGuard.tarpit(conn.RemoteAddr(), &tp); d > 0 {
		time.Sleep(d)
		tp.release()
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := handshake(); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Time{})
	return nil
}

// inboundWebALPN 是 TCP 直连类 TLS 入站（Trojan、VLESS、VMess 的 tcp+tls 与
// AnyTLS）对外宣告的 ALPN，与常见 Web 服务器一致。以前一个都不设，客户端给了
// h2 / http/1.1 服务端也不选，这本身就是「不是网站」的特征。
var inboundWebALPN = []string{"h2", "http/1.1"}

// inboundWebALPNCache 是 base 配置到其 Web ALPN 派生配置的缓存：键是 base 的
// 弱指针，base 回收时由 runtime.AddCleanup 删条目（入站重建换证书会换新的 base）。
var inboundWebALPNCache sync.Map // weak.Pointer[tls.Config] → *tls.Config

// inboundWebALPNConfig 按基础 tls.Config 指针缓存 withInboundWebALPN 的派生结果。
// 同一入站加载得到的 base 在进程内不变；交给 serverTLSHandshake 之后不得再改 base 字段。
func inboundWebALPNConfig(base *tls.Config) *tls.Config {
	key := weak.Make(base)
	if v, ok := inboundWebALPNCache.Load(key); ok {
		return v.(*tls.Config)
	}
	derived := withInboundWebALPN(base)
	actual, loaded := inboundWebALPNCache.LoadOrStore(key, derived)
	if !loaded {
		runtime.AddCleanup(base, func(k weak.Pointer[tls.Config]) {
			inboundWebALPNCache.Delete(k)
		}, key)
	}
	return actual.(*tls.Config)
}

// withInboundWebALPN 给 TCP 直连类 TLS 配置挂上 inboundWebALPN（已显式设了
// NextProtos 的不动）。客户端宣告的 ALPN 与之完全不重叠时（例如只给 h3 或
// 自定义串），退回不选 ALPN 照常握手：Go 默认会以 no_application_protocol
// 拒绝，那会让以前能连上的客户端连不上。返回的是新配置，不改 config。
// 加载期（如 AnyTLS）可直接调用；每条连接握手应走 inboundWebALPNConfig 缓存派生。
func withInboundWebALPN(config *tls.Config) *tls.Config {
	out := config.Clone()
	if len(out.NextProtos) != 0 || out.GetConfigForClient != nil {
		return withHelloObserver(out)
	}
	noALPN := out.Clone()
	out.NextProtos = append([]string(nil), inboundWebALPN...)
	out.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if len(hello.SupportedProtos) == 0 || alpnOverlaps(hello.SupportedProtos, inboundWebALPN) {
			return nil, nil
		}
		return noALPN, nil
	}
	return withHelloObserver(out)
}

func alpnOverlaps(client, server []string) bool {
	for _, c := range client {
		for _, s := range server {
			if c == s {
				return true
			}
		}
	}
	return false
}

// serverTLSHandshake 在调用方（连接自己的 goroutine）里做服务端 TLS 握手：
// 限时 timeout，ctx 取消（适配器 Close）也会打断它。使用 inboundWebALPNConfig
// 缓存的派生配置，握手不会改到共享的 base。只给 TCP 直连承载用。
func serverTLSHandshake(ctx context.Context, conn net.Conn, config *tls.Config, timeout time.Duration) (*tls.Conn, error) {
	tlsConn := tls.Server(conn, inboundWebALPNConfig(config))
	if err := withHandshakeDeadline(conn, timeout, func() error { return tlsConn.HandshakeContext(ctx) }); err != nil {
		return nil, err
	}
	return tlsConn, nil
}

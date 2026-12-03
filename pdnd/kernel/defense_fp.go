package kernel

// ClientHello 指纹信号（DEF-601，docs/node-defense/DESIGN.md）。
//
// TLS 入站与 REALITY 入站在握手之前都能看到完整的 ClientHello；这里用 internal/tlsfp 判断它是否来自已知的扫描工具
// （nmap 的真实探测向量，加两条保守的形状规则），命中就发一条 scanner_fp 信号。信号只进来源评分，不直接丢连接：
// 指纹说明的是「用了什么工具」，不是「这个来源是谁」。真实客户端（浏览器、sing-box、mihomo、v2ray 的 uTLS 指纹）
// 在 tlsfp 的测试里逐个核对过不会命中。

import (
	"crypto/tls"
	"net"
	"sync/atomic"

	"github.com/aegispanel/nodeagent/internal/tlsfp"
)

// fpInspected 数的是被解析并分类过的 ClientHello（防御总开关关闭时一条都不数、也不解析）。
var fpInspected atomic.Int64

func fpObserving() bool {
	return defaultSourceGuard.active(CurrentDefenseConfig())
}

func observeHello(remote net.Addr, h *tlsfp.Hello) {
	if !tlsfp.Classify(h).Scanner() {
		return
	}
	defaultSourceGuard.signal(remote, ScenarioScannerFP, "")
}

// observeRealityHello 接在 reality.Config.OnClientHello 上，hello 是握手消息原文（不含记录头）。
// 调用方持有镜像锁，所以这里绝不能 panic，也不能阻塞。
func observeRealityHello(remote net.Addr, hello []byte) {
	defer func() { _ = recover() }()
	if !fpObserving() {
		return
	}
	fpInspected.Add(1)
	h, err := tlsfp.ParseHandshake(hello)
	if err != nil {
		return
	}
	observeHello(remote, h)
}

// observeTLSHello 在 tls.Config.GetConfigForClient 里被调用：标准库已经解析了 ClientHello，
// 用 ClientHelloInfo 还原同一份指纹。panic 一律吞掉——观测不能让握手失败。
func observeTLSHello(info *tls.ClientHelloInfo) {
	defer func() { _ = recover() }()
	if info == nil || info.Conn == nil || !fpObserving() {
		return
	}
	fpInspected.Add(1)
	observeHello(info.Conn.RemoteAddr(), tlsfp.FromClientHelloInfo(info))
}

// withHelloObserver 在 cfg 的 GetConfigForClient 前面挂上指纹观测，原有的回调照常执行。cfg 必须是调用方自己的副本。
func withHelloObserver(cfg *tls.Config) *tls.Config {
	inner := cfg.GetConfigForClient
	cfg.GetConfigForClient = func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		observeTLSHello(info)
		if inner == nil {
			return nil, nil
		}
		return inner(info)
	}
	return cfg
}

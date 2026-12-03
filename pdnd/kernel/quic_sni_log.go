package kernel

import (
	"crypto/tls"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"
)

// hy2 / TUIC 握手 SNI 记录：面板开订阅水印后，不校验证书的 hy2 / TUIC 线路按凭据下发专属 SNI
// （第一段后接 -8 位短码）。节点把握手里的 SNI 记进日志，有人拿泄露的配置试连时，
// 后台「溯源」页粘贴这几行就能按短码查回账号。来源按连接错误日志同一粒度截断（IPv4 /24、IPv6 /48）。
//
// 只读 ClientHello，不改握手：GetConfigForClient 返回 nil 即沿用原配置。
// 同一（入站、来源、SNI）在 sniLogWindow 内只记一条；表满就整表清空，不让扫描器撑大内存。
// hy2 / TUIC 在认证之前就记，SNI 由对端随意填：每换一个 SNI 就绕过上面的去重，所以另有两道
// 与 SNI 无关的预算，按固定窗口计、不随去重表清空而重置：每个入站每窗口最多 budget 条（缺省 sniLogBudget），
// 同一来源网段每窗口最多 sniLogPerSource 条。超出的不记、也不进去重表，下个窗口照常记。

const (
	sniLogWindow    = time.Minute
	sniLogMaxKeys   = 4096
	sniLogMaxLen    = 253
	sniLogBudget    = 600
	sniLogPerSource = 30
)

type sniLogger struct {
	tag, protocol string
	now           func() time.Time
	emit          func(tag, protocol, remote, sni string)

	// budget 是每窗口总条数上限；hy2 / TUIC 取 sniLogBudget，认证后才记的 Reality 全节点共用一份、放宽到 sniLogMaxKeys。
	budget int

	mu   sync.Mutex
	seen map[string]time.Time
	// 预算窗口：起点、本窗口已写条数、各来源已写条数（来源数到 sniLogMaxKeys 后新来源不记）。
	windowStart time.Time
	emitted     int
	perSource   map[string]int
}

func newSNILogger(tag, protocol string) *sniLogger {
	return &sniLogger{tag: tag, protocol: protocol, now: time.Now, emit: emitSNILog, budget: sniLogBudget, seen: map[string]time.Time{}, perSource: map[string]int{}}
}

func emitSNILog(tag, protocol, remote, sni string) {
	slog.Info("握手 SNI", "inbound", tag, "protocol", protocol, "remote", remote, "sni", sni)
}

// observe 记一次握手；返回是否真的写了日志（测试用）。
func (l *sniLogger) observe(hello *tls.ClientHelloInfo) bool {
	if hello == nil {
		return false
	}
	sni := strings.ToLower(strings.TrimSpace(hello.ServerName))
	if sni == "" {
		sni = "-"
	}
	if len(sni) > sniLogMaxLen {
		sni = sni[:sniLogMaxLen]
	}
	remote := ""
	if hello.Conn != nil {
		remote = base.MaskRemoteAddr(hello.Conn.RemoteAddr())
	}
	return l.record(remote, sni)
}

// record 按（来源、值）限频后写一条日志；返回是否真的写了。
func (l *sniLogger) record(remote, sni string) bool {
	key := remote + "|" + sni
	now := l.now()
	l.mu.Lock()
	if last, ok := l.seen[key]; ok && now.Sub(last) < sniLogWindow {
		l.mu.Unlock()
		return false
	}
	if now.Sub(l.windowStart) >= sniLogWindow || now.Before(l.windowStart) {
		l.windowStart, l.emitted = now, 0
		clear(l.perSource)
	}
	n, known := l.perSource[remote]
	if l.emitted >= l.budget || n >= sniLogPerSource || (!known && len(l.perSource) >= sniLogMaxKeys) {
		l.mu.Unlock()
		return false
	}
	l.emitted++
	l.perSource[remote] = n + 1
	if len(l.seen) >= sniLogMaxKeys {
		clear(l.seen)
	}
	l.seen[key] = now
	l.mu.Unlock()
	l.emit(l.tag, l.protocol, remote, sni)
	return true
}

// withSNILog 给入站 TLS 配置挂上 SNI 记录。配置已有 GetConfigForClient 时原样保留、先记再交给它。
func withSNILog(cfg *tls.Config, tag, protocol string) *tls.Config {
	l := newSNILogger(tag, protocol)
	next := cfg.GetConfigForClient
	cfg.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		l.observe(hello)
		if next != nil {
			return next(hello)
		}
		return nil, nil
	}
	return cfg
}

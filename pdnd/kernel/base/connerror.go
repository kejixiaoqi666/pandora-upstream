package base

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// 连接错误的分类、脱敏与对端地址处理：纯函数，不依赖内核其他部分。

// 连接失败的分类。Stage 回答「卡在哪一步」，分类回答「为什么」：同样卡在
// session，auth 说明客户端凭据不对，upstream 说明节点出站有问题，protocol
// 多半是扫描器或客户端协议配错。日志与限流都按这一维聚合。
const (
	// ConnErrAuth：凭据不对——UUID、密码、PSK、token 校验不过。
	ConnErrAuth = "auth"
	// ConnErrLimit：凭据对，但用户的设备数（或 hy2 / TUIC 的 UDP 会话数）到上限了。
	ConnErrLimit = "limit"
	// ConnErrUpstream：鉴权已过，经 DataPlane 拨目标或开 UDP 失败（含路由拒绝）。
	ConnErrUpstream = "upstream"
	// ConnErrTLS：TLS 记录层或握手层的错误。
	ConnErrTLS = "tls"
	// ConnErrTimeout：读写超时，最常见的是握手阶段对端不说话。
	ConnErrTimeout = "timeout"
	// ConnErrTruncated：握手读到一半对端断开。
	ConnErrTruncated = "truncated"
	// ConnErrReset：对端 RST / 管道断开。
	ConnErrReset = "reset"
	// ConnErrProtocol：其余一切——请求头非法、版本或命令不支持、首包不是本协议。
	ConnErrProtocol = "protocol"
)

// classifiedConnError 给错误挂一个分类，错误文本原样不变。
//
// 用包装而不是改错误文本，是因为各协议的错误信息已经被测试和运维文档引用，
// 分类只是附加在它身上的一维，不该反过来改动它。
type classifiedConnError struct {
	category string
	err      error
}

func (e *classifiedConnError) Error() string { return e.err.Error() }
func (e *classifiedConnError) Unwrap() error { return e.err }

// MarkConnError 在失败点把分类钉在错误上；err 为 nil 时返回 nil。
func MarkConnError(category string, err error) error {
	if err == nil {
		return nil
	}
	return &classifiedConnError{category: category, err: err}
}

// ReplayedError 标记「重放命中」：认证类错误里最强的一种敌意证据（凭据没错，是被录下来再发的）。
// 防御层按类型识别它，不看错误文本。
type ReplayedError struct{ err error }

func (e *ReplayedError) Error() string { return e.err.Error() }
func (e *ReplayedError) Unwrap() error { return e.err }

// MarkReplay 在失败点把「重放命中」钉在错误上，同时仍归 auth 分类。
func MarkReplay(err error) error {
	if err == nil {
		return nil
	}
	return MarkConnError(ConnErrAuth, &ReplayedError{err: err})
}

// AuthAttemptError 给认证失败挂上「这次用的是哪个凭据」的 16 位哈希，让防御层能数一个来源在窗口内
// 换了几个凭据（1 个是过期订阅反复重试，很多个是爆破）。哈希不可逆、不出节点，上报的只是个数（DESIGN I9）。
type AuthAttemptError struct {
	err  error
	hash uint16
}

func (e *AuthAttemptError) Error() string { return e.err.Error() }
func (e *AuthAttemptError) Unwrap() error { return e.err }

// Hash 是凭据的 16 位哈希。
func (e *AuthAttemptError) Hash() uint16 { return e.hash }

// MarkAuthAttempt 在失败点把凭据哈希钉在认证错误上，同时归 auth 分类；credential 为空时只归类。
func MarkAuthAttempt(err error, credential []byte) error {
	if err == nil {
		return nil
	}
	if len(credential) == 0 {
		return MarkConnError(ConnErrAuth, err)
	}
	return MarkConnError(ConnErrAuth, &AuthAttemptError{err: err, hash: CredentialHash(credential)})
}

// CredentialHash 是凭据的 16 位 FNV-1a 折叠哈希：只用来数「有几个不同的」，碰撞只会让个数少一点。
func CredentialHash(credential []byte) uint16 {
	h := fnv.New64a()
	_, _ = h.Write(credential)
	v := h.Sum64()
	return uint16(v ^ (v >> 16) ^ (v >> 32) ^ (v >> 48))
}

// DeviceLimitError 是各协议「设备数到上限」的统一写法，文本保持 "<协议> device limit"。
func DeviceLimitError(protocol string) error {
	return MarkConnError(ConnErrLimit, fmt.Errorf("%s device limit", protocol))
}

// ClassifyConnError 把错误归到上面的分类之一。
//
// 失败点打过标记的优先；否则按标准库的错误类型判断；都不像的归 protocol。
// 这里只看类型不看文本，唯一的例外是 TLS：crypto/tls 的大部分握手错误
// 只是 "tls: ..." 前缀的字符串，没有可供 errors.As 的类型。
func ClassifyConnError(err error) string {
	var marked *classifiedConnError
	if errors.As(err, &marked) {
		return marked.category
	}
	var netErr net.Error
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &netErr) && netErr.Timeout():
		return ConnErrTimeout
	case errors.Is(err, io.ErrUnexpectedEOF):
		return ConnErrTruncated
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.ECONNABORTED):
		return ConnErrReset
	case isTLSError(err):
		return ConnErrTLS
	}
	return ConnErrProtocol
}

func isTLSError(err error) bool {
	var record tls.RecordHeaderError
	var alert tls.AlertError
	var verify *tls.CertificateVerificationError
	if errors.As(err, &record) || errors.As(err, &alert) || errors.As(err, &verify) {
		return true
	}
	return strings.Contains(err.Error(), "tls: ")
}

// AdmissionError 是 QUIC 系协议（TUIC / Hysteria2）子流入场的两道检查：
// 上下文里没有已认证用户归 auth，设备数到上限归 limit，都过了返回 nil。
func AdmissionError(protocol string, authorized, admitted bool) error {
	if !authorized {
		return MarkConnError(ConnErrAuth, fmt.Errorf("%s user is not authorized", protocol))
	}
	if !admitted {
		return DeviceLimitError(protocol)
	}
	return nil
}

// ============================================================
//  脱敏
// ============================================================

// 错误文本会带上不该落盘的东西：上游库把 UUID 拼进 "unknown user"，拨号
// 错误带着目标 IP:port 与域名，HTTP 代理解析失败会回显整段 URL。这里按
// 「宁可多抹」的原则把它们换成占位符，留下的只是错误的骨架。
var connReasonScrubbers = []struct {
	pattern *regexp.Regexp
	replace string
}{
	{regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`), "<uuid>"},
	{regexp.MustCompile(`(?i)\[?[0-9a-f]{0,4}(:[0-9a-f]{0,4}){2,7}(%[0-9a-z]+)?\]?(:[0-9]+)?`), "<addr>"},
	{regexp.MustCompile(`[0-9]{1,3}(\.[0-9]{1,3}){3}(:[0-9]+)?`), "<addr>"},
	{regexp.MustCompile(`(?i)[a-z0-9_-]+(\.[a-z0-9_-]+)*\.[a-z][a-z0-9-]+(:[0-9]+)?`), "<host>"},
	// 长串：hex 哈希、base64 密钥。不含 '-'，免得把 xtls-rprx-vision-udp443 这类 flow 名也抹掉。
	{regexp.MustCompile(`[A-Za-z0-9+/=_]{20,}`), "<redacted>"},
}

// connReasonMaxBytes 限制单条原因的长度，挡住对端塞进来的超长回显。
const connReasonMaxBytes = 160

// SanitizeConnErrorReason 返回可以落盘的错误原因：抹掉凭据、地址、域名与长串，
// 去掉控制字符，再截断。
func SanitizeConnErrorReason(err error) string {
	if err == nil {
		return ""
	}
	reason := err.Error()
	for _, scrub := range connReasonScrubbers {
		reason = scrub.pattern.ReplaceAllString(reason, scrub.replace)
	}
	reason = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, reason)
	if len(reason) > connReasonMaxBytes {
		cut := connReasonMaxBytes
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = reason[:cut] + "…"
	}
	return reason
}

// MaskRemoteAddr 把对端地址截成网段：IPv4 留 /24，IPv6 留 /48，丢掉端口。
//
// 与面板 ratelimit.ByIPPrefix 的聚合粒度一致。网段足够判断「是同一批
// 扫描器」还是「某个用户所在的运营商」，又不在节点日志里留下用户的完整
// IP——完整在线 IP 只经 gRPC 控制流交给面板，不该在本机日志里再存一份。
func MaskRemoteAddr(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	var ip netip.Addr
	switch a := addr.(type) {
	case *net.TCPAddr:
		ip, _ = netip.AddrFromSlice(a.IP)
	case *net.UDPAddr:
		ip, _ = netip.AddrFromSlice(a.IP)
	default:
		if ap, err := netip.ParseAddrPort(addr.String()); err == nil {
			ip = ap.Addr()
		} else if parsed, err := netip.ParseAddr(addr.String()); err == nil {
			ip = parsed
		}
	}
	if !ip.IsValid() {
		return ""
	}
	ip = ip.Unmap()
	bits := 48
	if ip.Is4() {
		bits = 24
	}
	prefix, err := ip.WithZone("").Prefix(bits)
	if err != nil {
		return ""
	}
	return prefix.String()
}

// RemoteAddr 取连接对端的 IP；不是 TCP 或取不到返回 false。
func RemoteAddr(conn net.Conn) (netip.Addr, bool) {
	if conn == nil {
		return netip.Addr{}, false
	}
	ra := conn.RemoteAddr()
	if ta, ok := ra.(*net.TCPAddr); ok && ta != nil {
		if a, ok := netip.AddrFromSlice(ta.IP); ok {
			return a.Unmap().WithZone(""), true
		}
	}
	return netip.Addr{}, false
}

// StringAddr 把 "ip:port" 字符串包成 net.Addr，只为交给 MaskRemoteAddr 截网段。
type StringAddr string

func (a StringAddr) Network() string { return "" }
func (a StringAddr) String() string  { return string(a) }

package kernel

import (
	"encoding/hex"
	"log/slog"
	"net"
	"strings"

	"github.com/aegispanel/nodeagent/kernel/base"
)

// Reality 专属 short_id 记录：面板开订阅水印后，给声明了 reality_sid_mark_v1 的服务器上的 Reality 线路
// 按凭据下发专属 short_id（原 short_id 前 4 字节 + 凭据派生的 4 字节码，见 internal/reality/short_id_mark.go）。
// 认证通过且用的是专属 short_id 时记一条（带这次握手的 SNI，内鬼组专用 SNI 模式下据此看出走的是哪个 SNI），
// 后台「溯源」页粘贴这行就能查回账号。
// 限频与来源截断同 hy2 / TUIC 的握手 SNI 记录（quic_sni_log.go）。TCP 上的 Reality 与 XHTTP 的 HTTP/3 Reality 都记。

var realitySIDLog = func() *sniLogger {
	l := newSNILogger("", "reality")
	l.budget = sniLogMaxKeys
	l.emit = func(_, _, remote, value string) {
		// value 是 local|sni|sid：local 可能是 IPv6 带方括号，不含 |；sni 由握手解析而来，同样不含 |
		local, rest, _ := strings.Cut(value, "|")
		sni, sid, _ := strings.Cut(rest, "|")
		slog.Info("Reality 专属 short_id", "local", local, "remote", remote, "sni", sni, "short_id", sid)
	}
	return l
}()

// observeRealityShortID 接在 reality Host 的 ObserveShortID 上，也接在 XHTTP HTTP/3 REALITY 上（xhttp.Server.ObserveShortID）。
func observeRealityShortID(local, remote net.Addr, sni string, shortID [8]byte) {
	defer func() { _ = recover() }()
	loc := ""
	if local != nil {
		loc = local.String()
	}
	sni = strings.ReplaceAll(sni, "|", "")
	realitySIDLog.record(base.MaskRemoteAddr(remote), loc+"|"+sni+"|"+hex.EncodeToString(shortID[:]))
}

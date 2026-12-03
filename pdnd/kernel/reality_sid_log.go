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
// 认证通过且用的是专属 short_id 时记一条，后台「溯源」页粘贴这行就能查回账号。
// 限频与来源截断同 hy2 / TUIC 的握手 SNI 记录（quic_sni_log.go）。只覆盖 TCP 上的 Reality；XHTTP 的 HTTP/3 Reality 不记。

var realitySIDLog = func() *sniLogger {
	l := newSNILogger("", "reality")
	l.emit = func(_, _, remote, value string) {
		i := strings.LastIndexByte(value, '|')
		local, sid := value[:max(i, 0)], value[i+1:]
		slog.Info("Reality 专属 short_id", "local", local, "remote", remote, "short_id", sid)
	}
	return l
}()

// observeRealityShortID 接在 reality Host 的 ObserveShortID 上。
func observeRealityShortID(local, remote net.Addr, shortID [8]byte) {
	defer func() { _ = recover() }()
	loc := ""
	if local != nil {
		loc = local.String()
	}
	realitySIDLog.record(base.MaskRemoteAddr(remote), loc+"|"+hex.EncodeToString(shortID[:]))
}

package kernel

import (
	"crypto/tls"
	"fmt"
	"github.com/aegispanel/nodeagent/internal/confnum"
	"time"
)

// hysteria2TLSConfig keeps the protocol adapter independent from sing-box's
// certificate loader while satisfying sing-quic's small TLS configuration
// contract. The QUIC service upgrades this config with HTTP/3 ALPN itself.
type hysteria2TLSConfig struct{ std *tls.Config }

// parseHysteriaDuration 读一个时长字段：数字按整秒，字符串按 Go 时长语法。
func parseHysteriaDuration(value any) (time.Duration, error) {
	d, ok := confnum.Duration(value)
	if !ok {
		return 0, fmt.Errorf("must be a duration or seconds")
	}
	return d, nil
}

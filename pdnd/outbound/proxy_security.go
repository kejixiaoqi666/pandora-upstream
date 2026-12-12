package outbound

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"strings"

	"github.com/gofrs/uuid/v5"
	M "github.com/sagernet/sing/common/metadata"
	aTLS "github.com/sagernet/sing/common/tls"

	"github.com/aegispanel/nodeagent/internal/reality"
)

// 这一组文件是「拨第三方节点」的客户端出站：vless / vmess / trojan / anytls / hysteria2 / tuic。
// 键名与面板链式组外部落地一致（平铺）：server / server_port / uuid / password / tls / sni / alpn /
// insecure / fingerprint；REALITY 用 reality_public_key（base64url）与 reality_short_id（十六进制）。
// 只做裸 TCP 承载（不做 ws / grpc / httpupgrade）：面板导入时同样只收这一种，配了别的传输在这里报错，
// 而不是悄悄按裸 TCP 拨出去——那会握手失败且看不出原因。

// streamSecurity 是 TCP 类代理协议外面那层：明文、TLS 或 REALITY。
type streamSecurity struct {
	tls     TLSConfig
	reality *reality.Config
}

// parseStreamSecurity 读 TLS / REALITY 设置。forceTLS 用于协议本身就跑在 TLS 里的（trojan、anytls）。
func parseStreamSecurity(settings map[string]any, forceTLS bool) (streamSecurity, error) {
	var sec streamSecurity
	if network := strings.ToLower(Str(settings, "network")); network != "" && network != "tcp" {
		return sec, fmt.Errorf("传输方式 %q 尚未支持，只能用裸 TCP", network)
	}
	if pk := Str(settings, "reality_public_key"); pk != "" {
		key, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(pk, "="))
		if err != nil || len(key) != 32 {
			return sec, fmt.Errorf("reality_public_key 需要 32 字节 base64url 公钥")
		}
		sid := Str(settings, "reality_short_id")
		shortID, err := hex.DecodeString(sid)
		if err != nil || len(shortID) > 8 {
			return sec, fmt.Errorf("reality_short_id 需要不超过 16 位的十六进制")
		}
		sni := Str(settings, "sni")
		if sni == "" {
			sni = Str(settings, "server_name")
		}
		if sni == "" {
			return sec, fmt.Errorf("REALITY 需要 sni（伪装站域名）")
		}
		// REALITY 的 ClientHello 由 internal/reality 自己构造，fingerprint 对它不起作用；
		// 分享链接几乎总带 fp=chrome，这里接受而不报错。
		sec.reality = &reality.Config{ServerName: sni, PublicKey: key, ShortId: shortID,
			NextProtos: Strings(settings, "alpn"), MinVersion: reality.VersionTLS13,
			CurvePreferences: []reality.CurveID{reality.X25519}, SessionTicketsDisabled: true}
		return sec, nil
	}
	if forceTLS {
		settings = withTLS(settings)
	}
	cfg, err := ParseTLS(settings)
	if err != nil {
		return sec, err
	}
	sec.tls = cfg
	return sec, nil
}

// withTLS 返回打开了 tls 的 settings 副本（不改调用方的 map）。
func withTLS(settings map[string]any) map[string]any {
	if _, nested := settings["tls"].(map[string]any); nested {
		return settings
	}
	out := make(map[string]any, len(settings)+1)
	for k, v := range settings {
		out[k] = v
	}
	out["tls"] = true
	return out
}

func (s streamSecurity) secured() bool { return s.reality != nil || s.tls.Enabled }

// wrap 在已连上的 TCP 连接上完成 TLS / REALITY 握手；明文时原样返回。握手失败由调用方关连接。
func (s streamSecurity) wrap(ctx context.Context, conn net.Conn, server M.Socksaddr) (net.Conn, error) {
	if s.reality != nil {
		rc := reality.Client(conn, s.reality)
		if err := rc.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("REALITY 握手失败: %w", err)
		}
		return rc, nil
	}
	if !s.tls.Enabled {
		return conn, nil
	}
	return s.tls.Client(ctx, conn, server.Fqdn)
}

// dialSecured 连上游并完成 TLS / REALITY；握手期间按 ctx 与握手超时设截止时间。
func dialSecured(ctx context.Context, d Dialer, server M.Socksaddr, sec streamSecurity, proto string) (net.Conn, error) {
	raw, err := d.DialContext(ctx, "tcp", server)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 上游: %w", proto, err)
	}
	finish := guardHandshake(ctx, raw)
	conn, err := sec.wrap(ctx, raw, server)
	finish()
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	return conn, nil
}

// parseUUID 严格解析 UUID：第三方节点的 uuid 写错时宁可报错，不像上游库那样退回 UUIDv5 派生。
func parseUUID(settings map[string]any) ([16]byte, string, error) {
	raw := Str(settings, "uuid")
	id, err := uuid.FromString(raw)
	if err != nil {
		return [16]byte{}, "", fmt.Errorf("uuid 无效")
	}
	return id, id.String(), nil
}

// quicTLS 把标准库 tls.Config 包成 sing 的 tls.Config，给 hysteria2 / tuic 客户端用。
type quicTLS struct{ std *tls.Config }

func newQUICTLS(settings map[string]any, server M.Socksaddr) (*quicTLS, error) {
	cfg, err := ParseTLS(withTLS(settings))
	if err != nil {
		return nil, err
	}
	if cfg.Fingerprint != "" {
		return nil, fmt.Errorf("QUIC 协议不支持 TLS 指纹（fingerprint）")
	}
	std := cfg.StdConfig(server.Fqdn)
	std.MinVersion = tls.VersionTLS13
	if len(std.NextProtos) == 0 {
		std.NextProtos = []string{"h3"}
	}
	return &quicTLS{std: std}, nil
}

func (c *quicTLS) ServerName() string                  { return c.std.ServerName }
func (c *quicTLS) SetServerName(v string)              { c.std.ServerName = v }
func (c *quicTLS) NextProtos() []string                { return append([]string(nil), c.std.NextProtos...) }
func (c *quicTLS) SetNextProtos(v []string)            { c.std.NextProtos = append([]string(nil), v...) }
func (c *quicTLS) STDConfig() (*aTLS.STDConfig, error) { return c.std, nil }
func (c *quicTLS) Clone() aTLS.Config                  { return &quicTLS{std: c.std.Clone()} }
func (c *quicTLS) Client(conn net.Conn) (aTLS.Conn, error) {
	return &quicTLSConn{Conn: tls.Client(conn, c.std)}, nil
}

type quicTLSConn struct{ *tls.Conn }

func (c *quicTLSConn) NetConn() net.Conn { return c.Conn.NetConn() }

package outbound

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strings"

	"github.com/aegispanel/nodeagent/flesswire"
	"github.com/aegispanel/nodeagent/internal/jsoncheck"
	"github.com/aegispanel/nodeagent/internal/reality"
	M "github.com/sagernet/sing/common/metadata"
)

func init() { Register("fless", newFless) }

// ValidateFlessSettings与构造共用解析器，不拨号或监听。
func ValidateFlessSettings(settings map[string]any) error {
	_, _, err := parseFlessConfig(settings)
	return err
}

// FlessConfig 是开发中的standard/asymmetric配置；每条路径独立验证安全参数。
type FlessConfig struct {
	Server      string         `json:"server"`
	ServerPort  uint16         `json:"server_port"`
	Password    string         `json:"password"`
	ServerName  string         `json:"server_name"`
	PublicKey   string         `json:"public_key"`
	ShortID     string         `json:"short_id"`
	Carrier     string         `json:"carrier"`
	Fragment    bool           `json:"fragment,omitempty"`
	WireVersion int            `json:"wire_version"`
	Topology    string         `json:"topology,omitempty"`
	Scope       string         `json:"scope,omitempty"`
	UserID      int64          `json:"user_id,omitempty"`
	Downlink    *FlessEndpoint `json:"downlink,omitempty"`
}

type flessOut struct {
	instanceIdentity
	tag    string
	client *flesswire.Client
}

var errFlessConnect = errors.New("fless 上游连接或认证失败")

func parseFlessConfig(settings map[string]any) (FlessConfig, *reality.Config, error) {
	var cfg FlessConfig
	b, err := json.Marshal(settings)
	if err != nil {
		return cfg, nil, errors.New("fless 配置无法编码")
	}
	if err := jsoncheck.ObjectNoNull(b); err != nil {
		return cfg, nil, err
	}
	if err := validateFlessFragmentJSON(b); err != nil {
		return cfg, nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, nil, errors.New("fless 配置字段或类型不合法")
	}
	if cfg.Server == "" || strings.ContainsAny(cfg.Server, " /\\\t\r\n") || cfg.ServerPort != 443 || cfg.Password == "" || cfg.WireVersion != 1 {
		return cfg, nil, errors.New("fless 需要有效服务器、443 端口、凭据与 wire_version=1")
	}
	if cfg.ServerName == "" || strings.ContainsAny(cfg.ServerName, " /\\\t\r\n") {
		return cfg, nil, errors.New("fless 需要有效 server_name")
	}
	if cfg.Carrier == "" {
		cfg.Carrier = "ftps"
	}
	if cfg.Carrier != "direct" && cfg.Carrier != "ftps" && cfg.Carrier != "webdav" {
		return cfg, nil, errors.New("fless 承载不支持")
	}
	key, err := base64.RawURLEncoding.DecodeString(cfg.PublicKey)
	if err != nil || len(key) != 32 || bytes.Equal(key, make([]byte, 32)) {
		return cfg, nil, errors.New("fless public_key 需要 32 字节 base64url 公钥")
	}
	shortID, err := hex.DecodeString(cfg.ShortID)
	if err != nil || len(cfg.ShortID)%2 != 0 || len(shortID) > 8 {
		return cfg, nil, errors.New("fless short_id 需要不超过 16 位的偶数位十六进制")
	}
	if err := validateFlessTopology(&cfg); err != nil {
		return cfg, nil, err
	}
	return cfg, &reality.Config{ServerName: cfg.ServerName, PublicKey: key, ShortId: shortID,
		MinVersion: reality.VersionTLS13, CurvePreferences: []reality.CurveID{reality.X25519},
		SessionTicketsDisabled: true}, nil
}

func newFless(o Options) (Outbound, error) {
	cfg, tlsConfig, err := parseFlessConfig(o.Settings)
	if err != nil {
		return nil, err
	}
	if o.Dialer == nil {
		return nil, errors.New("fless 缺少上游拨号器")
	}
	if cfg.Topology == "asymmetric" {
		return newAsymmetricFless(o, cfg, tlsConfig)
	}
	server := M.ParseSocksaddrHostPort(cfg.Server, cfg.ServerPort)
	client, err := flesswire.NewClient(context.Background(), flesswire.ClientOptions{
		Password: cfg.Password, Carrier: cfg.Carrier,
		Dial: func(ctx context.Context) (net.Conn, error) {
			raw, err := o.Dialer.DialContext(ctx, "tcp", server)
			if err != nil {
				return nil, errFlessConnect
			}
			finish := guardHandshake(ctx, raw)
			conn := reality.Client(flessHandshakeConn(raw, cfg.Fragment), tlsConfig)
			err = conn.HandshakeContext(ctx)
			finish()
			if err != nil {
				_ = raw.Close()
				return nil, errFlessConnect
			}
			return conn, nil
		},
	})
	if err != nil {
		return nil, err
	}
	return &flessOut{tag: o.Tag, client: client}, nil
}

func (f *flessOut) Tag() string  { return f.tag }
func (f *flessOut) Type() string { return "fless" }
func (f *flessOut) Close() error { return f.client.Close() }

func (f *flessOut) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	conn, err := f.client.DialTCP(ctx, dest)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errFlessConnect
	}
	return conn, nil
}

func (f *flessOut) ListenUDP(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	conn, err := f.client.ListenUDP(ctx, dest)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errFlessConnect
	}
	return conn, nil
}

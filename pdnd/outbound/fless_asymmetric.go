package outbound

import (
	"context"
	"encoding/hex"
	"errors"
	"net"

	"github.com/aegispanel/nodeagent/flesswire"
	"github.com/aegispanel/nodeagent/internal/reality"
	M "github.com/sagernet/sing/common/metadata"
)

// FlessEndpoint 明确拥有一条路径的全部安全参数，不能将上行身份隐式套给下行。
type FlessEndpoint struct {
	Server     string `json:"server"`
	ServerPort uint16 `json:"server_port"`
	ServerName string `json:"server_name"`
	PublicKey  string `json:"public_key"`
	ShortID    string `json:"short_id"`
	Carrier    string `json:"carrier"`
	Fragment   bool   `json:"fragment,omitempty"`
}

func validateFlessTopology(cfg *FlessConfig) error {
	if cfg.Topology == "" {
		cfg.Topology = "standard"
	}
	if cfg.Topology == "standard" {
		if cfg.Scope != "" || cfg.UserID != 0 || cfg.Downlink != nil {
			return errors.New("fless standard 不接受非对称参数")
		}
		return nil
	}
	if cfg.Topology != "asymmetric" || cfg.UserID <= 0 || cfg.Downlink == nil {
		return errors.New("fless 非对称配置不完整")
	}
	if _, err := flessScope(cfg.Scope); err != nil {
		return err
	}
	_, _, err := parseFlessConfig(flessEndpointSettings(*cfg.Downlink, cfg.Password))
	return err
}

func flessScope(value string) ([16]byte, error) {
	var scope [16]byte
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != len(scope) {
		return scope, errors.New("fless scope需要32位十六进制")
	}
	copy(scope[:], decoded)
	if scope == [16]byte{} {
		return scope, errors.New("fless scope不能全零")
	}
	return scope, nil
}

func flessEndpointSettings(e FlessEndpoint, password string) map[string]any {
	return map[string]any{"server": e.Server, "server_port": e.ServerPort, "server_name": e.ServerName,
		"public_key": e.PublicKey, "short_id": e.ShortID, "carrier": e.Carrier, "fragment": e.Fragment, "password": password, "wire_version": 1}
}

func newAsymmetricFless(o Options, cfg FlessConfig, upTLS *reality.Config) (Outbound, error) {
	scope, err := flessScope(cfg.Scope)
	if err != nil {
		return nil, err
	}
	down, downTLS, err := parseFlessConfig(flessEndpointSettings(*cfg.Downlink, cfg.Password))
	if err != nil {
		return nil, err
	}
	options := flesswire.AsymmetricClientOptions{Scope: scope, UserID: cfg.UserID, Password: cfg.Password,
		Dial: func(ctx context.Context, direction byte) (net.Conn, error) {
			endpoint, security := cfg, upTLS
			if direction == flesswire.DirectionDown {
				endpoint, security = down, downTLS
			}
			raw, err := o.Dialer.DialContext(ctx, "tcp", M.ParseSocksaddrHostPort(endpoint.Server, endpoint.ServerPort))
			if err != nil {
				return nil, errFlessConnect
			}
			finish := guardHandshake(ctx, raw)
			conn := reality.Client(flessHandshakeConn(raw, endpoint.Fragment), security)
			err = conn.HandshakeContext(ctx)
			finish()
			if err != nil {
				_ = raw.Close()
				return nil, errFlessConnect
			}
			carrier, err := flesswire.ClientCarrier(ctx, conn, endpoint.Carrier)
			if err != nil {
				_ = conn.Close()
				return nil, errFlessConnect
			}
			return carrier, nil
		}}
	client, err := flesswire.NewClient(context.Background(), flesswire.ClientOptions{Password: cfg.Password, Asymmetric: &options})
	if err != nil {
		return nil, err
	}
	return &flessOut{tag: o.Tag, client: client}, nil
}

// MigrateDownlink 是显式宿主操作；不启用自动节点选择或其它协议回落。
func (f *flessOut) MigrateDownlink(ctx context.Context) error {
	if err := f.client.MigrateDownlink(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errFlessConnect
	}
	return nil
}

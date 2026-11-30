package kernel

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"

	"github.com/aegispanel/nodeagent/flesswire"
	"github.com/aegispanel/nodeagent/internal/jsoncheck"
)

// relay 来自面板下发的入站配置（spec.Config.Raw["relay"]），按面板配置对待；文件路径只指本机专用内部 PKI，
// 不读取面板节点身份。入口拨 owner 只连公网地址（flessAdapter.relayDialer），owner 在哪个地址上监听不限。
type flessRelayConfig struct {
	Role       string   `json:"role"`
	Address    string   `json:"address"`
	CertPath   string   `json:"cert_path"`
	KeyPath    string   `json:"key_path"`
	CAPath     string   `json:"ca_path"`
	PeerPins   []string `json:"peer_pins"`
	ServerName string   `json:"server_name,omitempty"`
}

func parseFlessRelay(spec InboundSpec) (*flessRelayConfig, error) {
	value, exists := spec.Config.Raw["relay"]
	if !exists {
		return nil, nil
	}
	invalid := errors.New("fless内部链需要非对称模式、entry/owner角色、独立IP端口及专用mTLS配置")
	topology, _, err := flessTopology(spec.Config.Raw)
	if err != nil || topology != "asymmetric" || value == nil {
		return nil, invalid
	}
	wire, err := json.Marshal(value)
	if err != nil || len(wire) > 16384 || jsoncheck.Object(wire) != nil {
		return nil, invalid
	}
	// 不接受null充当缺省；所有可选值要么不传，要么具有明确类型。
	tokens := json.NewDecoder(bytes.NewReader(wire))
	for {
		token, err := tokens.Token()
		if err == io.EOF {
			break
		}
		if err != nil || token == nil {
			return nil, invalid
		}
	}
	var cfg flessRelayConfig
	decoder := json.NewDecoder(bytes.NewReader(wire))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil || (cfg.Role != "entry" && cfg.Role != "owner") {
		return nil, invalid
	}
	endpoint, err := netip.ParseAddrPort(cfg.Address)
	if err != nil || endpoint.Port() == 0 || endpoint.Port() == 443 || endpoint.Addr().Zone() != "" {
		return nil, invalid
	}
	address := endpoint.Addr().Unmap()
	if address.IsUnspecified() || address.IsMulticast() || address.IsLinkLocalUnicast() {
		return nil, invalid
	}
	cfg.Address = netip.AddrPortFrom(address, endpoint.Port()).String()
	if cfg.CertPath == "" || cfg.KeyPath == "" || cfg.CAPath == "" || len(cfg.PeerPins) == 0 || len(cfg.PeerPins) > 4 {
		return nil, invalid
	}
	if (cfg.Role == "entry" && cfg.ServerName == "") || (cfg.Role == "owner" && cfg.ServerName != "") {
		return nil, invalid
	}
	for _, value := range cfg.PeerPins {
		pin, err := hex.DecodeString(value)
		if err != nil || len(pin) != 32 || bytes.Equal(pin, make([]byte, 32)) {
			return nil, invalid
		}
	}
	return &cfg, nil
}

func (c *flessRelayConfig) security() (flesswire.RelaySecurity, error) {
	invalid := errors.New("fless内部链专用证书或信任配置不可用")
	read := func(path string) ([]byte, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, invalid
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
		if err != nil || len(data) > 64<<10 {
			return nil, invalid
		}
		return data, nil
	}
	certPEM, err := read(c.CertPath)
	if err != nil {
		return flesswire.RelaySecurity{}, err
	}
	keyPEM, err := read(c.KeyPath)
	if err != nil {
		return flesswire.RelaySecurity{}, err
	}
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return flesswire.RelaySecurity{}, invalid
	}
	ca, err := read(c.CAPath)
	if err != nil {
		return flesswire.RelaySecurity{}, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return flesswire.RelaySecurity{}, invalid
	}
	out := flesswire.RelaySecurity{Certificate: certificate, PeerCA: pool, ServerName: c.ServerName}
	for _, value := range c.PeerPins {
		pin, err := hex.DecodeString(value)
		if err != nil || len(pin) != 32 {
			return flesswire.RelaySecurity{}, invalid
		}
		out.PeerPins = append(out.PeerPins, [32]byte(pin))
	}
	return out, nil
}

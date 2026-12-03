package kernel

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/jsoncheck"
	"github.com/aegispanel/nodeagent/kernel/base"
)

// 附加入口只属于同一适配器，复用用户表、owner和流量账目；每个地址仍只监听443。
// 不允许用scope把另一个适配器或进程的独立状态表冒充同一owner。
type flessListenerConfig struct {
	Listen      string          `json:"listen"`
	Carrier     string          `json:"carrier"`
	Dest        string          `json:"dest"`
	ServerNames []string        `json:"server_names"`
	PrivateKey  string          `json:"private_key"`
	ShortIDs    []string        `json:"short_ids"`
	MaxTimeDiff json.RawMessage `json:"max_time_diff"`
	Xver        int             `json:"xver"`
}

type flessListener struct {
	listener net.Listener
	carrier  string
}

func flessAdditionalSpecs(spec InboundSpec) ([]InboundSpec, error) {
	value, exists := spec.Config.Raw["additional_listeners"]
	if !exists {
		return nil, nil
	}
	invalid := errors.New("fless 附加入口需要非对称模式、1至3个独立IP地址及完整REALITY配置")
	if base.RawString(spec.Config.Raw, "topology") != "asymmetric" || value == nil {
		return nil, invalid
	}
	wire, err := json.Marshal(value)
	if err != nil || len(wire) > 32768 {
		return nil, invalid
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(wire, &entries); err != nil || len(entries) == 0 || len(entries) > 3 {
		return nil, invalid
	}
	configs := make([]flessListenerConfig, len(entries))
	for i, entry := range entries {
		if err := jsoncheck.Object(entry); err != nil {
			return nil, invalid
		}
		// encoding/json会将标量或字符串数组项的null静默解成零值，不能当作缺省。
		tokens := json.NewDecoder(bytes.NewReader(entry))
		for {
			token, err := tokens.Token()
			if err == io.EOF {
				break
			}
			if err != nil || token == nil {
				return nil, invalid
			}
		}
		decoder := json.NewDecoder(bytes.NewReader(entry))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&configs[i]); err != nil {
			return nil, invalid
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return nil, invalid
		}
	}
	primary, err := netip.ParseAddr(spec.Config.Listen)
	primary = primary.Unmap()
	if err != nil || primary.IsUnspecified() || primary.IsMulticast() || primary.Zone() != "" {
		return nil, invalid
	}
	seen := map[netip.Addr]bool{primary.Unmap(): true}
	out := make([]InboundSpec, 0, len(configs))
	for _, cfg := range configs {
		address, err := netip.ParseAddr(cfg.Listen)
		address = address.Unmap()
		if err != nil || address.IsUnspecified() || address.IsMulticast() || address.Zone() != "" || seen[address.Unmap()] {
			return nil, invalid
		}
		seen[address.Unmap()] = true
		raw := map[string]any{"security": "reality", "network": "tcp", "wire_version": 1,
			"topology": "asymmetric", "scope": spec.Config.Raw["scope"], "carrier": cfg.Carrier,
			"dest": cfg.Dest, "server_names": cfg.ServerNames, "private_key": cfg.PrivateKey,
			"short_ids": cfg.ShortIDs, "xver": cfg.Xver}
		if len(cfg.MaxTimeDiff) > 0 {
			var value any
			if err := json.Unmarshal(cfg.MaxTimeDiff, &value); err != nil {
				return nil, invalid
			}
			raw["max_time_diff"] = value
		}
		next := spec
		next.Config = core.InboundConfig{Tag: spec.Config.Tag, Protocol: "fless", Listen: address.String(), Port: 443, Raw: raw}
		if err := (&flessAdapter{}).Validate(next); err != nil {
			return nil, invalid
		}
		out = append(out, next)
	}
	return out, nil
}

func openFlessListeners(spec InboundSpec, open func(InboundSpec) (net.Listener, error)) ([]flessListener, error) {
	extra, err := flessAdditionalSpecs(spec)
	if err != nil {
		return nil, err
	}
	var listeners []flessListener
	for _, endpoint := range append([]InboundSpec{spec}, extra...) {
		listener, err := open(endpoint)
		if err != nil {
			if listener != nil {
				_ = listener.Close()
			}
			closeFlessListeners(listeners)
			return nil, err
		}
		listeners = append(listeners, flessListener{listener: listener, carrier: flessCarrier(endpoint)})
	}
	return listeners, nil
}

func closeFlessListeners(listeners []flessListener) {
	for _, endpoint := range listeners {
		if endpoint.listener != nil {
			_ = endpoint.listener.Close()
		}
	}
}

func flessCarrier(spec InboundSpec) string {
	if carrier := base.RawString(spec.Config.Raw, "carrier"); carrier != "" {
		return carrier
	}
	return "ftps"
}

package kernel

import (
	"context"
	"net"
	"testing"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
)

type flessEndpointDialer struct {
	flessLoopDialer
	down string
}

func (d flessEndpointDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if destination.Fqdn == "down.example.test" {
		return (&net.Dialer{}).DialContext(ctx, network, d.down)
	}
	return d.flessLoopDialer.DialContext(ctx, network, destination)
}

func TestFlessAdditionalListenerConfig(t *testing.T) {
	primary, _, _ := anyTLSRealityRaw(t, "decoy.example.test:443")
	primary["wire_version"], primary["topology"], primary["scope"] = 1, "asymmetric", "01010101010101010101010101010101"
	endpoint, _, _ := anyTLSRealityRaw(t, "other.example.test:443")
	delete(endpoint, "security")
	endpoint["listen"], endpoint["carrier"] = "127.0.0.2", "webdav"
	for _, tc := range []struct {
		name   string
		change func(map[string]any, map[string]any)
		valid  bool
	}{
		{"valid", func(map[string]any, map[string]any) {}, true},
		{"standard", func(p, _ map[string]any) { p["topology"] = "standard"; delete(p, "scope") }, false},
		{"unknown", func(_, e map[string]any) { e["scope"] = "other" }, false},
		{"wrong_type", func(_, e map[string]any) { e["carrier"] = 1 }, false},
		{"null_carrier", func(_, e map[string]any) { e["carrier"] = nil }, false},
		{"null_xver", func(_, e map[string]any) { e["xver"] = nil }, false},
		{"null_time", func(_, e map[string]any) { e["max_time_diff"] = nil }, false},
		{"null_short_id_item", func(_, e map[string]any) { e["short_ids"] = []any{nil} }, false},
		{"null_server_name_item", func(_, e map[string]any) { e["server_names"] = []any{"example.com", nil} }, false},
		{"bad_carrier", func(_, e map[string]any) { e["carrier"] = "other" }, false},
		{"bad_key", func(_, e map[string]any) { e["private_key"] = "invalid" }, false},
		{"missing_key", func(_, e map[string]any) { delete(e, "private_key") }, false},
		{"wildcard", func(_, e map[string]any) { e["listen"] = "0.0.0.0" }, false},
		{"mapped_wildcard", func(_, e map[string]any) { e["listen"] = "::ffff:0.0.0.0" }, false},
		{"mapped_multicast", func(_, e map[string]any) { e["listen"] = "::ffff:224.0.0.1" }, false},
		{"null_entry", func(p, _ map[string]any) { p["additional_listeners"] = []any{nil} }, false},
		{"multicast", func(_, e map[string]any) { e["listen"] = "224.0.0.1" }, false},
		{"duplicate", func(_, e map[string]any) { e["listen"] = "127.0.0.1" }, false},
		{"mapped_duplicate", func(_, e map[string]any) { e["listen"] = "::ffff:127.0.0.1" }, false},
		{"hostname", func(_, e map[string]any) { e["listen"] = "node.example.test" }, false},
		{"null", func(p, _ map[string]any) { p["additional_listeners"] = nil }, false},
		{"empty", func(p, _ map[string]any) { p["additional_listeners"] = []any{} }, false},
		{"too_many", func(p, e map[string]any) { p["additional_listeners"] = []any{e, e, e, e} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, e := make(map[string]any), make(map[string]any)
			for k, v := range primary {
				p[k] = v
			}
			for k, v := range endpoint {
				e[k] = v
			}
			p["additional_listeners"] = []any{e}
			tc.change(p, e)
			spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: p}}
			err := (&flessAdapter{}).Validate(spec)
			if (err == nil) != tc.valid {
				t.Fatalf("配置校验=%v，期望有效=%v", err, tc.valid)
			}
			if tc.valid {
				extra, err := flessAdditionalSpecs(spec)
				if err != nil || len(extra) != 1 || extra[0].Config.Raw["private_key"] != endpoint["private_key"] || flessCarrier(extra[0]) != "webdav" {
					t.Fatal("附加入口未保留独立安全配置：", err)
				}
			}
		})
	}
}

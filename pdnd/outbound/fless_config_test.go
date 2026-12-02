package outbound

import (
	"encoding/base64"
	"testing"
)

func TestFlessConfigRejectsExplicitNull(t *testing.T) {
	key := make([]byte, 32)
	key[0] = 9
	for _, field := range []string{"carrier", "short_id", "topology", "scope", "user_id", "downlink"} {
		t.Run(field, func(t *testing.T) {
			settings := map[string]any{"server": "node.example.test", "server_port": 443, "password": "public-fixture", "server_name": "node.example.test", "public_key": base64.RawURLEncoding.EncodeToString(key), "wire_version": 1}
			settings[field] = nil
			if err := ValidateFlessSettings(settings); err == nil {
				t.Fatal("显式null被当成缺省配置接受")
			}
		})
	}
}

func TestFlessConfigStrict(t *testing.T) {
	good := map[string]any{"server": "node.example.test", "server_port": 443, "password": "public-fixture", "server_name": "node.example.test", "public_key": base64.RawURLEncoding.EncodeToString(make([]byte, 32)), "short_id": "01020304", "wire_version": 1}
	key := make([]byte, 32)
	key[0] = 9
	good["public_key"] = base64.RawURLEncoding.EncodeToString(key)
	if _, _, err := parseFlessConfig(good); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]any{"server_port": 443.5, "wire_version": 2, "carrier": "unknown", "short_id": "123", "public_key": "invalid", "insecure": true, "topology": "asymmetric", "fragment": "true"} {
		t.Run(name, func(t *testing.T) {
			cfg := make(map[string]any)
			for k, v := range good {
				cfg[k] = v
			}
			cfg[name] = value
			if _, _, err := parseFlessConfig(cfg); err == nil {
				t.Fatal("无效或尚未接入配置被接受")
			}
		})
	}
}

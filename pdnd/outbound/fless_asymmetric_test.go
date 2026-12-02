package outbound

import (
	"encoding/base64"
	"testing"
)

func flessAsymmetricFixture() map[string]any {
	key := make([]byte, 32)
	key[0] = 9
	endpoint := map[string]any{"server": "node.example.test", "server_port": 443, "server_name": "node.example.test", "public_key": base64.RawURLEncoding.EncodeToString(key), "short_id": "01020304", "carrier": "direct"}
	settings := make(map[string]any)
	for k, v := range endpoint {
		settings[k] = v
	}
	settings["password"], settings["wire_version"] = "public-fless-fixture", 1
	settings["topology"], settings["scope"], settings["user_id"] = "asymmetric", "01010101010101010101010101010101", 9901
	settings["downlink"] = endpoint
	return settings
}

func TestFlessAsymmetricStrictConfig(t *testing.T) {
	if _, _, err := parseFlessConfig(flessAsymmetricFixture()); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]any{"topology": "unknown", "scope": "bad", "user_id": 0, "downlink": nil} {
		t.Run(key, func(t *testing.T) {
			cfg := flessAsymmetricFixture()
			cfg[key] = value
			if _, _, err := parseFlessConfig(cfg); err == nil {
				t.Fatal("不完整安全参数被接受")
			}
		})
	}
	for key, value := range map[string]any{"server_port": 8443, "public_key": "invalid", "insecure": true, "carrier": "unknown"} {
		t.Run("down_"+key, func(t *testing.T) {
			cfg := flessAsymmetricFixture()
			cfg["downlink"].(map[string]any)[key] = value
			if _, _, err := parseFlessConfig(cfg); err == nil {
				t.Fatal("下行安全参数未独立校验")
			}
		})
	}
}

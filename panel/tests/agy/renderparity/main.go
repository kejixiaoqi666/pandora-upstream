// 对比基线（v2026.12.15）与当前渲染实现在全格式、全特性矩阵上的输出字节一致性。
// 用法：go run ./tests/agy/renderparity > /tmp/parity.tsv
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

func main() {
	markSum := sha256.Sum256([]byte("parity-watermark-cred"))
	mark := render.MarkFromDigest(markSum[:])

	baseNodes := []render.Node{
		{
			Name:        "HK-VLESS-WS",
			Type:        "vless",
			Host:        "198.51.100.1",
			Port:        443,
			CountryCode: "HK",
			Config: map[string]any{
				"tls": true, "network": "ws", "server_name": "cdn.example.test",
				"ws-opts": map[string]any{"path": "/ws", "headers": map[string]any{"Host": "ws.example.test"}},
			},
		},
		{
			Name:        "JP-VMess-gRPC",
			Type:        "vmess",
			Host:        "198.51.100.2",
			Port:        8443,
			CountryCode: "JP",
			Config: map[string]any{
				"tls": true, "network": "grpc", "server_name": "grpc.example.test",
				"grpc-opts": map[string]any{"grpc-service-name": "tun"},
			},
		},
		{
			Name:        "SG-Trojan-TCP",
			Type:        "trojan",
			Host:        "198.51.100.3",
			Port:        443,
			CountryCode: "SG",
			Config:      map[string]any{"tls": true, "network": "tcp", "cert_path": "/c.pem", "key_path": "/k.pem", "server_name": "sg.example.test"},
		},
		{
			Name:        "US-SS2022",
			Type:        "shadowsocks",
			Host:        "198.51.100.4",
			Port:        8388,
			CountryCode: "US",
			Config:      map[string]any{"method": "aes-256-gcm"},
		},
		{
			Name:        "TW-Hy2",
			Type:        "hysteria2",
			Host:        "198.51.100.5",
			Port:        443,
			CountryCode: "TW",
			Config:      map[string]any{"cert_path": "/c.pem", "key_path": "/k.pem", "server_name": "hy2.example.test"},
		},
		{
			Name:        "CN-Chain-VLESS",
			Type:        "vless",
			Host:        "198.51.100.6",
			Port:        443,
			CountryCode: "SG",
			ChainGroup:  "chain-entry-1",
			ChainCode:   7,
			Config:      map[string]any{"tls": true, "network": "tcp", "server_name": "chain.example.test"},
		},
		{
			Name:        "KR-Fless-Exclusive",
			Type:        "fless",
			Host:        "198.51.100.7",
			Port:        443,
			CountryCode: "KR",
			Config: map[string]any{
				"server_names": []any{"fless.example.test"}, "short_ids": []any{"0a1b2c3d"}, "public_key": "pubkey-placeholder",
				"carrier": "webdav", "topology": "asymmetric", "scope": "1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f",
			},
		},
		{
			Name:        "AU-HY3-Exclusive",
			Type:        "hy3",
			Host:        "198.51.100.8",
			Port:        8443,
			CountryCode: "AU",
			Config: map[string]any{
				"cert_mode":        "self",
				"cert_fingerprint": "abababababababababababababababababababababababababababababababab",
				"hy3_caps":         "fec,mp,tcp-fallback",
			},
		},
	}

	ruleGroups := []render.RuleGroup{
		{Name: "Claude", Preset: render.PresetClaude, ExcludeCountries: []string{"CN"}, Rules: []string{"DOMAIN-SUFFIX,claude.ai"}},
		{Name: "Antigravity", Preset: render.PresetAntigravity, ExcludeCountries: []string{"CN"}, Rules: []string{"DOMAIN,antigravity.example.test"}},
		{Name: "CustomStream", ExcludeCountries: []string{"US"}, Rules: []string{"DOMAIN-SUFFIX,netflix.com"}},
	}

	st := render.Status{
		Upload:   123456789,
		Download: 987654321,
		Total:    10737418240,
		Expire:   time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC),
		Loc:      time.UTC,
	}

	type testCase struct {
		label string
		req   render.Request
	}
	formats := []render.Format{
		render.FormatClash,
		render.FormatClashPremium,
		render.FormatStash,
		render.FormatSingbox,
		render.FormatLoon,
		render.FormatSurfboard,
		render.FormatSurge,
		render.FormatQuantumultX,
		render.FormatSIP008,
		render.FormatShadowrocket,
		render.FormatURI,
	}

	var cases []testCase
	for _, f := range formats {
		for _, variant := range []string{"std", "prefix-fakeip-pandora"} {
			ua := "ClashMeta/1.19.0"
			if f == render.FormatSingbox {
				ua = "SFA/1.14.2 (sing-box 1.14.2)"
			}
			req := render.Request{
				Format:    f,
				Nodes:     baseNodes,
				ProxyUUID: "0b5d5d4e-7a1e-4c49-9d0e-3c3f0a6c2b11",
				UA:        ua,
				Options: render.Options{Singbox: render.SingboxTemplate{
					BlockAds: variant == "prefix-fakeip-pandora",
				}},
				ProtocolPrefix: variant == "prefix-fakeip-pandora",
				ClashFakeIP:    variant == "prefix-fakeip-pandora",
				InfoLines:      []string{"剩余流量：9.00 GB", "套餐到期：2027-06-01"},
				Status:         st,
				SubscribeURL:   "https://sub.example.test/s/token0123456789abcdef",
				Covers:         map[string]string{"198.51.100.1": "cover.example.test"},
				DoHURL:         "https://doh.example.test/s/token0123456789abcdef/dns-query",
				HostRewrites:   map[string]string{"198.51.100.2": "jp-cdn.example.test"},
				DoHBackups:     []string{"https://doh2.example.test/dns-query"},
				DNSBackups:     []string{"udp://223.5.5.5"},
				NodeUID:        4242,
				RuleGroups:     ruleGroups,
			}
			if variant == "prefix-fakeip-pandora" {
				req.PandoraTypes = []string{"fless", "hy3"}
				if f == render.FormatSingbox {
					req.UA = "SFA/1.10.0"
				}
			}
			cases = append(cases, testCase{label: string(f) + "/" + variant, req: req})
		}
	}

	for _, tc := range cases {
		body, ct, count := render.RenderRequest(tc.req)
		body = render.Watermark(body, tc.req.Format, mark)
		sum := sha256.Sum256(body)
		fmt.Printf("%s\t%s\t%d\t%d\t%s\n", tc.label, ct, count, len(body), hex.EncodeToString(sum[:]))
	}
}

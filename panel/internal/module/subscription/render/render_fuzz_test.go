package render

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// FuzzRenderAndDetectFormat 对订阅格式识别、参数解析与全格式渲染做模糊测试，守住不崩溃、不越界。
func FuzzRenderAndDetectFormat(f *testing.F) {
	f.Add("ClashMeta/1.0", "", "vless|ss", "HK,US", "hy3,fless", "Node-1\nNode", "node.example.com", uint16(443), `{"network":"ws","tls":true,"ws_path":"/ws","host":"cdn.example.com"}`, "Site · Plan")
	f.Add("Shadowrocket/2.0", "clash", "all", "", "", "测试节点", "2001:db8::1", uint16(8443), `{"method":"2022-blake3-aes-128-gcm","server_psk":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`, "备注\";\r\n")
	f.Add("sing-box 1.11", "uri", "hysteria2", "a|b", "fraw", "节点", "127.0.0.1", uint16(0), `{"obfs":{"type":"salamander","password":"p"},"hop_ports":"20000-20010"}`, "")
	f.Add("Mozilla/5.0", "quantumultx", "", strings.Repeat("x", 50), "", "a=b,c", "host", uint16(65535), `{"security":"reality","server_names":["a.com"],"short_ids":["01ab"],"public_key":"pk"}`, "x")

	formats := []Format{
		FormatClash, FormatClashPremium, FormatStash, FormatSingbox, FormatURI,
		FormatShadowrocket, FormatLoon, FormatSurfboard, FormatSIP008, FormatSurge, FormatQuantumultX,
	}

	f.Fuzz(func(t *testing.T, ua, explicit, typesParam, filterParam, pandoraHdr, nodeName, host string, port uint16, cfgJSON, profile string) {
		_ = DetectFormat(ua, explicit)
		_ = UAFamily(ua)
		types := ParseTypes(typesParam)
		keywords := ParseKeywords(filterParam)
		ptypes := ParsePandoraTypes(pandoraHdr)

		cd := ContentDisposition(ProfileName(profile, "", "Plan"))
		if strings.ContainsAny(cd, "\r\n") {
			t.Fatalf("ContentDisposition 含换行: %q", cd)
		}

		var cfg map[string]any
		if len(cfgJSON) <= 8192 {
			_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		}
		if cfg == nil {
			cfg = map[string]any{}
		}

		nodes := []Node{
			{
				Name:           nodeName,
				Type:           "vless",
				Host:           host,
				Port:           int(port),
				Config:         cfg,
				TrafficRate:    1.5,
				Tags:           []string{"tag1"},
				CountryCode:    "SG",
				RealitySIDMark: true,
			},
			{
				Name:   nodeName + "-ss",
				Type:   "shadowsocks",
				Host:   host,
				Port:   int(port),
				Config: cfg,
			},
			{
				Name:   nodeName + "-hy2",
				Type:   "hysteria2",
				Host:   host,
				Port:   int(port),
				Config: cfg,
			},
		}

		for _, fm := range formats {
			_, _, _ = RenderRequest(Request{
				Format:         fm,
				Nodes:          nodes,
				ProxyUUID:      "11111111-1111-4111-8111-111111111111",
				UA:             ua,
				Types:          types,
				Keywords:       keywords,
				ProtocolPrefix: true,
				ClashFakeIP:    true,
				InfoLines:      []string{profile},
				Status:         Status{Upload: 10, Download: 20, Total: 100, Expire: time.Unix(1800000000, 0)},
				SubscribeURL:   "https://sub.example.test/p/tok",
				PandoraTypes:   ptypes,
				NodeUID:        42,
			})
			_, _ = RenderExpired(fm, ExpiredNotice(time.Unix(1800000000, 0), time.UTC))
		}
	})
}

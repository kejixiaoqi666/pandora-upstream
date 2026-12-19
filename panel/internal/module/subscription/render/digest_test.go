package render

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestConfigDigestSensitivityAndStability(t *testing.T) {
	base := Request{
		Format:    FormatClash,
		ProxyUUID: "0b5d5d4e-7a1e-4c49-9d0e-3c3f0a6c2b11",
		UA:        "mihomo/1.19.0",
		Nodes:     benchNodesForDigest(t),
		InfoLines: []string{"剩余流量：9.00 GB", "套餐到期：2026-12-31"},
		Status:    Status{Upload: 10, Download: 20, Total: 1000, Expire: time.Unix(1800000000, 0)},
	}
	d1 := ConfigDigest(base, nil, "wm1", "v2026.12.15@abc")

	// InfoLines and traffic Status do NOT affect Clash ConfigDigest
	changedTraffic := base
	changedTraffic.InfoLines = []string{"剩余流量：5.00 GB"}
	changedTraffic.Status.Download = 500
	if d2 := ConfigDigest(changedTraffic, nil, "wm1", "v2026.12.15@abc"); d2 != d1 {
		t.Fatalf("traffic/InfoLines changed Clash ConfigDigest")
	}

	// Build version / commit MUST change ConfigDigest
	if ConfigDigest(base, nil, "wm1", "v2026.12.16@def") == d1 {
		t.Fatalf("buildTag did not change ConfigDigest")
	}

	// Config mutations MUST change digest
	withPrefix := base
	withPrefix.ProtocolPrefix = true
	if ConfigDigest(withPrefix, nil, "wm1", "v2026.12.15@abc") == d1 {
		t.Fatalf("ProtocolPrefix did not change ConfigDigest")
	}
	if ConfigDigest(base, nil, "wm2", "v2026.12.15@abc") == d1 {
		t.Fatalf("wmMark did not change ConfigDigest")
	}
	mutatedNode := base
	mutatedNode.Nodes = append([]Node(nil), base.Nodes...)
	mutatedNode.Nodes[0].Port++
	if ConfigDigest(mutatedNode, nil, "wm1", "v2026.12.15@abc") == d1 {
		t.Fatalf("node port did not change ConfigDigest")
	}

	// Complex/arbitrary Config types (json.Number, map[string]string, []map[string]any, struct) MUST NOT lose value
	complexA := base
	complexA.Nodes = []Node{{
		Name: "HK-Complex",
		Type: "vless",
		Host: "hk.example.test",
		Port: 443,
		Config: map[string]any{
			"rate":       json.Number("100"),
			"headers":    map[string]string{"Host": "cdn-a.example.test", "X-Test": "1"},
			"hops":       []map[string]any{{"port": json.Number("8443"), "proto": "udp"}},
			"extra_meta": struct{ Mode string }{Mode: "alpha"},
		},
	}}
	da := ConfigDigest(complexA, nil, "", "v1")

	complexB := base
	complexB.Nodes = []Node{{
		Name: "HK-Complex",
		Type: "vless",
		Host: "hk.example.test",
		Port: 443,
		Config: map[string]any{
			"rate":       json.Number("200"),
			"headers":    map[string]string{"Host": "cdn-a.example.test", "X-Test": "1"},
			"hops":       []map[string]any{{"port": json.Number("8443"), "proto": "udp"}},
			"extra_meta": struct{ Mode string }{Mode: "alpha"},
		},
	}}
	if ConfigDigest(complexB, nil, "", "v1") == da {
		t.Fatalf("json.Number value mutation did not change ConfigDigest")
	}

	complexC := base
	complexC.Nodes = []Node{{
		Name: "HK-Complex",
		Type: "vless",
		Host: "hk.example.test",
		Port: 443,
		Config: map[string]any{
			"rate":       json.Number("100"),
			"headers":    map[string]string{"Host": "cdn-b.example.test", "X-Test": "1"},
			"hops":       []map[string]any{{"port": json.Number("8443"), "proto": "udp"}},
			"extra_meta": struct{ Mode string }{Mode: "alpha"},
		},
	}}
	if ConfigDigest(complexC, nil, "", "v1") == da {
		t.Fatalf("map[string]string value mutation did not change ConfigDigest")
	}

	complexD := base
	complexD.Nodes = []Node{{
		Name: "HK-Complex",
		Type: "vless",
		Host: "hk.example.test",
		Port: 443,
		Config: map[string]any{
			"rate":       json.Number("100"),
			"headers":    map[string]string{"Host": "cdn-a.example.test", "X-Test": "1"},
			"hops":       []map[string]any{{"port": json.Number("9443"), "proto": "udp"}},
			"extra_meta": struct{ Mode string }{Mode: "alpha"},
		},
	}}
	if ConfigDigest(complexD, nil, "", "v1") == da {
		t.Fatalf("[]map[string]any element mutation did not change ConfigDigest")
	}

	complexE := base
	complexE.Nodes = []Node{{
		Name: "HK-Complex",
		Type: "vless",
		Host: "hk.example.test",
		Port: 443,
		Config: map[string]any{
			"rate":       json.Number("100"),
			"headers":    map[string]string{"Host": "cdn-a.example.test", "X-Test": "1"},
			"hops":       []map[string]any{{"port": json.Number("8443"), "proto": "udp"}},
			"extra_meta": struct{ Mode string }{Mode: "beta"},
		},
	}}
	if ConfigDigest(complexE, nil, "", "v1") == da {
		t.Fatalf("custom struct value mutation did not change ConfigDigest")
	}

	// Singbox UA dialector sensitivity
	sb := base
	sb.Format = FormatSingbox
	sb.UA = "SFA/1.10.0"
	sbOld := ConfigDigest(sb, nil, "", "v1")
	sb.UA = "SFA/1.12.0"
	if ConfigDigest(sb, nil, "", "v1") == sbOld {
		t.Fatalf("Singbox UA did not change ConfigDigest")
	}

	// Shadowrocket Status & Location sensitivity (STATUS line is embedded in body)
	sr := base
	sr.Format = FormatShadowrocket
	sr.Status.Loc = time.FixedZone("CST", 8*3600)
	sr1 := ConfigDigest(sr, nil, "", "v1")
	srDiffLoc := sr
	srDiffLoc.Status.Loc = time.FixedZone("EST", -5*3600)
	if ConfigDigest(srDiffLoc, nil, "", "v1") == sr1 {
		t.Fatalf("Shadowrocket Status.Loc did not change ConfigDigest")
	}
	sr.Status.Download += 1024
	if ConfigDigest(sr, nil, "", "v1") == sr1 {
		t.Fatalf("Shadowrocket Status did not change ConfigDigest")
	}
}

// TestConfigDigestEquivalence 随机生成全字段请求并做双向不变量校验：
// 1. 新法摘要相等 => 去掉 InfoLines 后 RenderRequest 输出正文必须逐字节相等；
// 2. 在剥离已知格式无关扰动后，旧法（直接 RenderRequest 正文）相等 => 新法摘要相等。
func TestConfigDigestEquivalence(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261207, 1))
	formats := []Format{
		FormatClash, FormatClashPremium, FormatStash, FormatSingbox,
		FormatLoon, FormatSurfboard, FormatSurge, FormatQuantumultX,
		FormatSIP008, FormatShadowrocket, FormatShadowrocketConfig, FormatURI,
	}
	locs := []*time.Location{nil, time.UTC, time.FixedZone("CST", 8*3600)}

	stripInfo := func(r Request) Request {
		out := r
		out.InfoLines = nil
		return out
	}

	genRequest := func(f Format) Request {
		nCount := 1 + rng.IntN(4)
		nodes := make([]Node, nCount)
		for i := range nodes {
			port := 10000 + rng.IntN(20000)
			cfg := map[string]any{
				"tls":     rng.IntN(2) == 1,
				"network": "ws",
				"ws-opts": map[string]any{"path": "/ws/" + strconv.Itoa(i), "headers": map[string]string{"Host": "ws.example.test"}},
			}
			nodes[i] = Node{
				Name:           "Node-" + strconv.Itoa(i),
				Type:           []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria2"}[rng.IntN(5)],
				Host:           "198.51.100." + strconv.Itoa(1+rng.IntN(200)),
				Port:           port,
				TrafficRate:    1.0 + float64(rng.IntN(5))*0.5,
				ECHConfigList:  []byte{0x00, byte(rng.IntN(10))},
				Tags:           []string{"tag-" + strconv.Itoa(rng.IntN(3))},
				CountryCode:    []string{"HK", "JP", "SG", "US"}[rng.IntN(4)],
				RealitySIDMark: rng.IntN(2) == 1,
				ChainGroup:     []string{"", "cg-1"}[rng.IntN(2)],
				ChainCode:      rng.IntN(100),
				Config:         cfg,
			}
		}
		ua := "mihomo/1.19.0"
		if f == FormatSingbox {
			ua = []string{"SFA/1.10.0", "SFA/1.12.0", "SFA/1.14.2 (sing-box 1.14.2)"}[rng.IntN(3)]
		}
		return Request{
			Format:    f,
			Nodes:     nodes,
			ProxyUUID: "0b5d5d4e-7a1e-4c49-9d0e-3c3f0a6c2b11",
			UA:        ua,
			Options: Options{Singbox: SingboxTemplate{
				GeositeURLPrefix: []string{"", "https://mirror.example.test/geosite/"}[rng.IntN(2)],
				GeoIPURLPrefix:   []string{"", "https://mirror.example.test/geoip/"}[rng.IntN(2)],
				BlockAds:         rng.IntN(2) == 1,
			}},
			Types:          []string{},
			Keywords:       []string{},
			ProtocolPrefix: rng.IntN(2) == 1,
			ClashFakeIP:    rng.IntN(2) == 1,
			InfoLines:      []string{"剩余流量：10 GB", "到期：2027-01-01"},
			Status: Status{
				Upload:   int64(rng.IntN(100000)),
				Download: int64(rng.IntN(100000)),
				Total:    int64(1000000 + rng.IntN(1000000)),
				Expire:   time.Unix(1800000000+int64(rng.IntN(10))*86400, 0).UTC(),
				Loc:      locs[rng.IntN(len(locs))],
			},
			SubscribeURL: "https://sub.example.test/s/token123456",
			Covers:       map[string]string{"198.51.100.1": "cover.example.test"},
			DoHURL:       "https://doh.example.test/dns-query",
			HostRewrites: map[string]string{"198.51.100.2": "cdn.example.test"},
			DoHBackups:   []string{"https://doh2.example.test/dns-query"},
			DNSBackups:   []string{"udp://223.5.5.5"},
			PandoraTypes: []string{"fless"},
			NodeUID:      int64(1000 + rng.IntN(9000)),
			RuleGroups: []RuleGroup{{
				Name:             "AI",
				Preset:           PresetClaude,
				ExcludeCountries: []string{"CN"},
				Rules:            []string{"DOMAIN-SUFFIX,openai.com"},
			}},
		}
	}

	const buildTag = "v2026.12.15@test"
	for i := 0; i < 200; i++ {
		f := formats[i%len(formats)]
		reqA := genRequest(f)
		// 构造一组在当前格式下仅改不影响输出正文字段（InfoLines、非对应格式的 UA/Status/ClashFakeIP 等）的扰动样本 reqB
		reqB := reqA
		reqB.InfoLines = []string{"不同流量提示 " + strconv.Itoa(i)}
		if f != FormatSingbox {
			reqB.UA = "other-ua-" + strconv.Itoa(i)
			reqB.Options.Singbox.BlockAds = !reqA.Options.Singbox.BlockAds
		}
		if f != FormatShadowrocket && f != FormatSIP008 {
			reqB.Status.Download += 99999
		}
		if f != FormatClash {
			reqB.ClashFakeIP = !reqA.ClashFakeIP
		}
		if f != FormatSurge && f != FormatSurfboard && f != FormatShadowrocketConfig {
			reqB.SubscribeURL = "https://other.example.test/" + strconv.Itoa(i)
		}

		// 验证方向一：旧法（stripInfo 后 RenderRequest 正文）相等 => 新法 ConfigDigest 相等
		bodyA, _, _ := RenderRequest(stripInfo(reqA))
		bodyB, _, _ := RenderRequest(stripInfo(reqB))
		digA := ConfigDigest(reqA, nil, "wm", buildTag)
		digB := ConfigDigest(reqB, nil, "wm", buildTag)
		if bytes.Equal(bodyA, bodyB) && digA != digB {
			t.Fatalf("case %d (%s): rendered bodies match but ConfigDigest differs", i, f)
		}

		// 验证方向二：新法 ConfigDigest 相等 => 去掉 InfoLines 后 RenderRequest 正文逐字节相等
		if digA == digB && !bytes.Equal(bodyA, bodyB) {
			t.Fatalf("case %d (%s): ConfigDigest matches but rendered bodies (without InfoLines) differ", i, f)
		}
	}
}

func benchNodesForDigest(t *testing.T) []Node {
	t.Helper()
	return []Node{
		{
			Name:   "HK-1",
			Type:   "vless",
			Host:   "hk.example.test",
			Port:   443,
			Config: map[string]any{"tls": true, "network": "ws", "ws-opts": map[string]any{"path": "/ws"}},
		},
	}
}

// ConfigDigest 是逐个字段手写的：渲染输入加了字段而摘要没跟上，改了那个字段 ETag 不变，客户端一直 304 停在旧配置上。
// 这里钉住几个输入结构的字段清单，加字段时这里红，提醒去 digest.go 把它算进摘要（或写明为什么不算）。
func TestConfigDigestCoversRenderInputs(t *testing.T) {
	want := map[string]string{
		"Request": "Format Nodes ProxyUUID UA Options Types Keywords ProtocolPrefix ClashFakeIP ClashMetaDNS InfoLines Status SubscribeURL Covers DoHURL HostRewrites DoHBackups DNSBackups PandoraTypes NodeUID RuleGroups",
		"Node":    "Name Type Host Port Config TrafficRate ECHConfigList Tags CountryCode RealitySIDMark ChainGroup ChainCode info",
		"Options": "Singbox", "SingboxTemplate": "GeositeURLPrefix GeoIPURLPrefix BlockAds",
		"Status": "Upload Download Total Expire Loc", "RuleGroup": "Name Rules ExcludeCountries Preset",
	}
	for _, v := range []any{Request{}, Node{}, Options{}, SingboxTemplate{}, Status{}, RuleGroup{}} {
		typ := reflect.TypeOf(v)
		names := make([]string, typ.NumField())
		for i := range names {
			names[i] = typ.Field(i).Name
		}
		if got := strings.Join(names, " "); got != want[typ.Name()] {
			t.Errorf("render.%s 的字段变了：%q；先把新字段算进 ConfigDigest（digest.go），再更新这里", typ.Name(), got)
		}
	}
}

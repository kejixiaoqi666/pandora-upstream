package render

import "testing"

type surgeQXRow struct {
	surge, qx cell
}

// surgeQXMatrix 是 Surge 与 Quantumult X 的逐夹具清单，写法与 loonSurfboardMatrix 相同：
// has 里的子串是渲染出的那一行，skip 里的子串是跳过原因。
func surgeQXMatrix() map[string]surgeQXRow {
	pub := fixtureRealityPub
	pw := "password=" + fixtureUUID
	return map[string]surgeQXRow{
		"ss-aes128": {
			surge: has("= ss, node.example.com, 8388", "encrypt-method=aes-128-gcm", pw, "udp-relay=true"),
			qx:    has("shadowsocks=node.example.com:8388", "method=aes-128-gcm", pw, "udp-relay=true", "tag=ss-aes128"),
		},
		"ss-chacha": {
			surge: has("encrypt-method=chacha20-ietf-poly1305", "udp-relay=true"),
			qx:    has("method=chacha20-ietf-poly1305", "udp-relay=true"),
		},
		// 手册与示例配置都只有单个密钥的 2022 写法，没有 iPSK:uPSK 冒号写法的依据，真机确认前跳过
		"ss2022-aes128": {surge: skip("Shadowsocks 2022"), qx: skip("Shadowsocks 2022")},
		"ss2022-aes256": {surge: skip("Shadowsocks 2022"), qx: skip("Shadowsocks 2022")},
		"ss2022-chacha": {surge: skip("Shadowsocks 2022"), qx: skip("Shadowsocks 2022")},
		"hy2-obfs": {
			surge: skip("salamander"),
			qx:    skip("hysteria2"),
		},
		"hy2-plain": {
			surge: has("= hysteria2, node.example.com, 8444", pw).without("salamander", "skip-cert-verify"),
			qx:    skip("hysteria2"),
		},
		"tuic": {
			surge: has("= tuic-v5,", "uuid="+fixtureUUID, pw, "alpn=h3", "sni=sni.example.com", "udp-relay=true"),
			qx:    skip("tuic"),
		},
		"anytls": {
			surge: has("= anytls,", pw, "sni=sni.example.com", "skip-cert-verify=true"),
			qx:    skip("anytls"),
		},
		"anytls-utls-fallback": {
			surge: has("= anytls,").without("decoy"),
			qx:    skip("anytls"),
		},
		"anytls-reality": {
			surge: skip("AnyTLS REALITY"),
			qx:    skip("anytls"),
		},
		"naive":          {surge: skip("naive"), qx: skip("naive")},
		"naive-insecure": {surge: skip("naive"), qx: skip("naive")},
		"naive-fallback": {surge: skip("naive"), qx: skip("naive")},
		"juicity":        {surge: skip("juicity"), qx: skip("juicity")},
		"mieru-tcp":      {surge: skip("mieru"), qx: skip("mieru")},
		"mieru-udp":      {surge: skip("mieru"), qx: skip("mieru")},
		"socks": {
			surge: has("= socks5, node.example.com, 1080", "udp-relay=false").without("socks5-tls"),
			qx:    has("socks5=node.example.com:1080", "username="+fixtureUUID, pw, "udp-relay=false").without("over-tls"),
		},
		"socks-udp": {
			surge: has("udp-relay=true"),
			qx:    has("udp-relay=true"),
		},
		"socks-tls": {
			surge: has("= socks5-tls,"),
			qx:    has("over-tls=true", "tls-verification=true"),
		},
		"http": {
			surge: has("= http, node.example.com, 8080,"),
			qx:    has("http=node.example.com:8080", "username="+fixtureUUID).without("over-tls"),
		},
		"http-tls": {
			surge: has("= https, node.example.com,"),
			qx:    has("over-tls=true", "tls-verification=true"),
		},
		"shadowtls": {
			surge: has("= ss,", "encrypt-method=aes-128-gcm", pw, "shadow-tls-password=stls-pass-1",
				"shadow-tls-sni=www.example.com", "shadow-tls-version=3", "udp-relay=false"),
			qx: skip("shadowtls"),
		},
		"trojan-tls-tcp": {
			// Trojan 在 Surge 里本身就是 TLS，没有 tls 开关
			surge: has("= trojan,", pw, "sni=sni.example.com", "skip-cert-verify=true", "udp-relay=true").without("tls=true"),
			qx:    has("trojan=node.example.com:7443", pw, "over-tls=true", "tls-verification=false", "tls-host=sni.example.com", "udp-relay=true"),
		},
		"trojan-tls-ws": {
			surge: has("= trojan,", "ws=true", "ws-path=/tw", "ws-headers=Host:cdn.example.com"),
			// 没配 SNI 且 Host 是 CDN 域名：wss 的 SNI 缺省跟 obfs-host，这里写成服务器地址
			qx: has("obfs=wss", "obfs-host=cdn.example.com", "obfs-uri=/tw", "tls-verification=true", "tls-host=node.example.com").without("over-tls"),
		},
		"trojan-tls-grpc":        {surge: skip("grpc"), qx: skip("grpc")},
		"trojan-tls-grpc-sni":    {surge: skip("grpc"), qx: skip("grpc")},
		"trojan-tls-httpupgrade": {surge: skip("httpupgrade"), qx: skip("httpupgrade")},
		"trojan-tls-fallback": {
			surge: has("= trojan,").without("decoy"),
			qx:    has("trojan=").without("decoy"),
		},
		"trojan-reality":          {surge: skip("REALITY"), qx: skip("REALITY")},
		"trojan-reality-fallback": {surge: skip("REALITY"), qx: skip("REALITY")},
		"vless-reality-vision": {
			surge: has("= vless, node.example.com, 443", "username="+fixtureUUID, "flow=xtls-rprx-vision", "reality-public-key="+pub, "reality-short-id=0a1b2c3d", "sni=www.example.com", "udp-relay=true").without("tls=true"),
			qx: has("vless=node.example.com:443", "method=none", pw, "obfs=over-tls", "tls-host=www.example.com",
				"reality-base64-pubkey="+pub, "reality-hex-shortid=0a1b2c3d", "vless-flow=xtls-rprx-vision").without("tls-verification"),
		},
		"vless-reality-multi": {
			surge: has("= vless,", "flow=xtls-rprx-vision", "reality-public-key="+pub, "reality-short-id="),
			qx:    has("reality-base64-pubkey="+pub, "reality-hex-shortid=", "vless-flow=xtls-rprx-vision"),
		},
		"vless-reality-grpc":     {surge: has("reality-public-key="+pub, "grpc=true", "grpc-service-name=vgrpc", "grpc-authority=node.example.com").without("flow="), qx: skip("grpc")},
		"vless-reality-xhttp":    {surge: has("reality-public-key="+pub, "xhttp=true", "xhttp-path=/xh", "xhttp-host=node.example.com").without("xhttp-mode"), qx: skip("xhttp")},
		"vless-xhttp-header":     {surge: skip("session_placement"), qx: skip("session_placement")},
		"vless-httpupgrade":      {surge: has("ws=true", "ws-http-upgrade=true", "ws-path=/vu", "ws-headers=Host:cdn.example.com").without("reality"), qx: skip("httpupgrade")},
		"vless-grpc":             {surge: skip("gRPC 必须有 TLS 或 REALITY"), qx: skip("grpc")},
		"vless-grpc-cdnhost":     {surge: skip("gRPC 必须有 TLS 或 REALITY"), qx: skip("grpc")},
		"vless-mkcp":             {surge: skip("mkcp"), qx: skip("mkcp")},
		"vless-mkcp-mask":        {surge: skip("mkcp"), qx: skip("mkcp")},
		"vless-reality-xhttp-h3": {surge: skip("xhttp-h3"), qx: skip("xhttp-h3")},
		"vless-ws": {
			surge: has("= vless,", "ws=true", "ws-path=/vw", "ws-headers=Host:cdn.example.com").without("tls=true", "reality"),
			qx:    has("vless=", "obfs=ws", "obfs-host=cdn.example.com", "obfs-uri=/vw").without("wss"),
		},
		"vless-ws-nohost": {
			surge: has("ws-headers=Host:node.example.com"),
			qx:    has("obfs-host=node.example.com"),
		},
		"vless-tcp-plain": {
			surge: has("= vless, node.example.com, 10087", "username="+fixtureUUID, "udp-relay=true").without("tls=true", "flow=", "ws="),
			qx:    has("vless=node.example.com:10087", "method=none").without("obfs="),
		},
		"vmess-tcp": {
			surge: has("= vmess, node.example.com, 10090", "username="+fixtureUUID, "vmess-aead=true", "udp-relay=true").without("tls=true", "ws="),
			qx:    has("vmess=node.example.com:10090", "method=chacha20-ietf-poly1305", pw).without("obfs="),
		},
		"vmess-ws": {
			surge: has("ws=true", "ws-path=/mw", "ws-headers=Host:cdn.example.com"),
			qx:    has("obfs=ws", "obfs-host=cdn.example.com", "obfs-uri=/mw"),
		},
		"vmess-grpc":        {surge: skip("grpc"), qx: skip("grpc")},
		"vmess-httpupgrade": {surge: skip("httpupgrade"), qx: skip("httpupgrade")},
		"vmess-xhttp":       {surge: skip("xhttp"), qx: skip("xhttp")},
		"vless-tls-h2":      {surge: skip("h2"), qx: skip("h2")},
		"vless-reality-h2":  {surge: skip("h2"), qx: skip("h2")},
		"vmess-tls-h2":      {surge: skip("h2"), qx: skip("h2")},
		"trojan-tls-h2":     {surge: skip("h2"), qx: skip("h2")},
		"trojan-legacy-cert": {
			surge: has("= trojan,").without("sni="),
			qx:    has("trojan=", "over-tls=true", "tls-verification=true"),
		},
	}
}

func TestSurgeQuantumultXMatrixCoversEveryFormFixture(t *testing.T) {
	matrix := surgeQXMatrix()
	fixtures := loadFixtures(t)
	nodes := make([]Node, 0, len(fixtures))
	for _, f := range fixtures {
		nodes = append(nodes, f.toNode())
	}
	nodes = uniqueNodeNames(nodes)
	rows := 0
	for i, n := range nodes {
		if g := fixtures[i].Group; g != groupForm && g != groupLegacy {
			continue
		}
		rows++
		row, ok := matrix[n.Name]
		if !ok {
			t.Errorf("%s: no matrix row", n.Name)
			continue
		}
		surgeLine, surgeSkip := nodeToSurge(n, fixtureUUID)
		checkCell(t, n.Name, "surge", row.surge, surgeLine, surgeSkip)
		qxLine, qxSkip := nodeToQuantumultX(n, fixtureUUID)
		checkCell(t, n.Name, "quantumultx", row.qx, qxLine, qxSkip)
	}
	if rows != len(matrix) {
		t.Fatalf("matrix has %d rows, form+legacy fixtures %d", len(matrix), rows)
	}
}

package tlsfp

import (
	"crypto/tls"
	"testing"

	utls "github.com/refraction-networking/utls"
)

func mustParse(t *testing.T, b []byte) *Hello {
	t.Helper()
	h, err := ParseRecord(b)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// nmap 的每一条真实探测都必须被认出来；masscan 不发 ClientHello，不在向量里（lab/capture-scanner-hello.sh）。
func TestClassifyNmapVectors(t *testing.T) {
	var exact int
	for _, f := range []string{"nmap-enum.hex", "nmap-ssl-cert.hex"} {
		for i, b := range loadVectors(t, f) {
			h := mustParse(t, b)
			v := Classify(h)
			if !v.Scanner() {
				t.Errorf("%s#%d %s 没有被认出", f, i, h.JA4())
			}
			if v.Rule == RuleExact {
				exact++
				if v.Tool != ToolNmap {
					t.Errorf("%s#%d 精确命中却不是 nmap：%+v", f, i, v)
				}
			}
		}
	}
	if exact == 0 {
		t.Error("没有任何向量走精确规则，指纹表可能全部失效")
	}
}

// 抓取到的真实客户端（curl、openssl）绝不能被当成扫描器。
func TestClassifyRealToolVectors(t *testing.T) {
	for _, f := range []string{"curl.hex", "openssl-tls12.hex", "openssl-tls13.hex"} {
		for i, b := range loadVectors(t, f) {
			h := mustParse(t, b)
			if v := Classify(h); v.Scanner() {
				t.Errorf("%s#%d %s 被误判为 %+v", f, i, h.JA4(), v)
			}
		}
	}
}

// 指纹表里的每一项都要对应某条实测向量（防止手滑写错一位而悄悄失效），并且不能与任何真实客户端预设相同。
func TestKnownScannerTableMatchesVectors(t *testing.T) {
	have := map[string]bool{}
	for _, f := range []string{"nmap-enum.hex", "nmap-ssl-cert.hex"} {
		for _, b := range loadVectors(t, f) {
			have[mustParse(t, b).JA4()] = true
		}
	}
	for fp, tool := range knownScanners {
		if !have[fp] {
			t.Errorf("指纹表里的 %s 在实测向量中不存在", fp)
		}
		if tool == "" {
			t.Errorf("%s 没有工具名", fp)
		}
	}
	for fp := range knownScanners {
		if len(fp) != 36 || fp[10] != '_' || fp[23] != '_' {
			t.Errorf("%q 不是 JA4 格式", fp)
		}
	}
	// 表里每一项都得是形状规则漏掉的，否则它是多余的；反过来，形状规则漏掉的向量都得在表里。
	for _, f := range []string{"nmap-enum.hex", "nmap-ssl-cert.hex"} {
		for i, b := range loadVectors(t, f) {
			h := mustParse(t, b)
			_, listed := knownScanners[h.JA4()]
			covered := structural(h).Scanner()
			if listed && covered {
				t.Errorf("%s#%d %s 已被形状规则覆盖，表项多余", f, i, h.JA4())
			}
			if !listed && !covered {
				t.Errorf("%s#%d %s 既不在表里也没被形状规则覆盖", f, i, h.JA4())
			}
		}
	}
}

var realClientPresets = map[string]utls.ClientHelloID{
	"chrome-auto": utls.HelloChrome_Auto, "chrome-120": utls.HelloChrome_120, "firefox": utls.HelloFirefox_Auto,
	"safari": utls.HelloSafari_Auto, "ios": utls.HelloIOS_Auto, "android-okhttp": utls.HelloAndroid_11_OkHttp,
	"edge": utls.HelloEdge_Auto, "360": utls.Hello360_Auto, "qq": utls.HelloQQ_Auto,
	"randomized-alpn": utls.HelloRandomizedALPN, "randomized-noalpn": utls.HelloRandomizedNoALPN,
}

// sing-box 与 mihomo 的 uTLS 出站（以及 REALITY 的 Chrome 指纹）都是这些预设；它们连节点时 SNI 必带。
// 每个预设握手多次，覆盖 GREASE 与扩展顺序的随机性。
func TestClassifyNeverFlagsRealClients(t *testing.T) {
	for name, id := range realClientPresets {
		for _, sni := range []string{"www.example.com", "a.b.c.d.example.org", ""} {
			for i := 0; i < 25; i++ {
				h := mustParse(t, utlsHello(t, id, sni))
				if v := Classify(h); v.Scanner() {
					t.Fatalf("%s sni=%q 被误判为 %+v（%s）", name, sni, v, h.JA4())
				}
			}
		}
	}
}

// Go 标准库客户端（zgrab 之外，sing-box 的非 uTLS 出站、各类 Go 程序用的就是它）。
func TestClassifyNeverFlagsGoClient(t *testing.T) {
	cfgs := []*tls.Config{
		{ServerName: "example.com", InsecureSkipVerify: true},
		{ServerName: "example.com", InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}},
		{InsecureSkipVerify: true},
		{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12},
	}
	for i, cfg := range cfgs {
		h := mustParse(t, stdHello(t, cfg))
		if v := Classify(h); v.Scanner() {
			t.Errorf("配置 %d 被误判为 %+v（%s）", i, v, h.JA4())
		}
	}
}

func TestClassifyRules(t *testing.T) {
	ciphers := func(n int) []uint16 {
		out := make([]uint16, n)
		for i := range out {
			out[i] = uint16(0xc000 + i)
		}
		return out
	}
	sni := rawExt{extServerName, sniData("example.com")}
	alpn := rawExt{extALPN, alpnData("h2")}
	cases := []struct {
		name string
		spec helloSpec
		want Verdict
	}{
		{"套件枚举：39 个不算", helloSpec{legacyVer: 0x0303, ciphers: ciphers(39), noExts: true}, Verdict{}},
		{"套件枚举：40 个无扩展", helloSpec{legacyVer: 0x0303, ciphers: ciphers(40), noExts: true}, Verdict{ToolEnumScan, RuleStructural}},
		{"套件枚举：3 个扩展", helloSpec{legacyVer: 0x0303, ciphers: ciphers(64), exts: []rawExt{{0x000b, nil}, {0x000a, nil}, {0x0023, nil}}}, Verdict{ToolEnumScan, RuleStructural}},
		{"套件枚举：4 个扩展不算", helloSpec{legacyVer: 0x0303, ciphers: ciphers(64), exts: []rawExt{{0x000b, nil}, {0x000a, nil}, {0x0023, nil}, {0x0017, nil}}}, Verdict{}},
		{"套件枚举：GREASE 不计入套件数", helloSpec{legacyVer: 0x0303, ciphers: append(ciphers(39), 0x0a0a), noExts: true}, Verdict{}},
		{"套件枚举：GREASE 不计入扩展数", helloSpec{legacyVer: 0x0303, ciphers: ciphers(64), exts: []rawExt{{0x000b, nil}, {0x000a, nil}, {0x0023, nil}, {0x0a0a, nil}}}, Verdict{ToolEnumScan, RuleStructural}},
		{"套件枚举：带 SNI 就放过", helloSpec{legacyVer: 0x0303, ciphers: ciphers(64), exts: []rawExt{sni}}, Verdict{}},
		{"套件枚举：带 ALPN 就放过", helloSpec{legacyVer: 0x0303, ciphers: ciphers(64), exts: []rawExt{alpn}}, Verdict{}},
		{"老版本无 SNI 无 ALPN", helloSpec{legacyVer: 0x0301, ciphers: ciphers(5), noExts: true}, Verdict{ToolLegacy, RuleStructural}},
		{"SSLv3", helloSpec{legacyVer: 0x0300, ciphers: ciphers(5), noExts: true}, Verdict{ToolLegacy, RuleStructural}},
		{"TLS 1.1 是上限", helloSpec{legacyVer: 0x0302, ciphers: ciphers(5), noExts: true}, Verdict{ToolLegacy, RuleStructural}},
		{"TLS 1.2 不算老", helloSpec{legacyVer: 0x0303, ciphers: ciphers(5), noExts: true}, Verdict{}},
		{"老版本带 SNI 放过", helloSpec{legacyVer: 0x0301, ciphers: ciphers(5), exts: []rawExt{sni}}, Verdict{}},
		{"老版本带 ALPN 放过", helloSpec{legacyVer: 0x0301, ciphers: ciphers(5), exts: []rawExt{alpn}}, Verdict{}},
		{"头里是老版本但 supported_versions 给了 1.3", helloSpec{legacyVer: 0x0301, ciphers: ciphers(5), exts: []rawExt{{extSupportedVersions, vec8(u16s(0x0304))}}}, Verdict{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, err := ParseHandshake(tc.spec.build())
			if err != nil {
				t.Fatal(err)
			}
			if got := Classify(h); got != tc.want {
				t.Fatalf("得到 %+v，期望 %+v（%s）", got, tc.want, h.JA4())
			}
		})
	}
	if Classify(nil).Scanner() {
		t.Error("nil 不是扫描器")
	}
}

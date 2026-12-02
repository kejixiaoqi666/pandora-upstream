package tlsfp

// Verdict 是一次分类的结果。零值表示「不是已知扫描工具」。
type Verdict struct {
	// Tool 是命中的工具或类别；空串表示没有命中。
	Tool string
	// Rule 是命中的规则：RuleExact（指纹逐字等于抓到的向量）或 RuleStructural（形状符合）。
	Rule string
}

// Scanner 报告是否命中。
func (v Verdict) Scanner() bool { return v.Tool != "" }

const (
	RuleExact      = "exact"
	RuleStructural = "structural"

	ToolNmap     = "nmap"
	ToolEnumScan = "cipher-enum"
	ToolLegacy   = "legacy-probe"
)

// 结构化规则的阈值。真实客户端的 ClientHello 总带 SNI 或 ALPN，浏览器与代理客户端两者都有；
// 密码套件枚举器（nmap ssl-enum-ciphers、sslscan 一类）一次塞满几十个套件，却几乎不带扩展。
const (
	enumMinCiphers = 40
	enumMaxExts    = 3
	// legacyMaxVersion 是 TLS 1.1：协商上限不超过它的 ClientHello 在今天只来自探测工具或极老的设备。
	legacyMaxVersion = 0x0302
)

// knownScanners 是 nmap 7.94 在实验室抓到的、形状规则覆盖不到的真实 ClientHello 的 JA4
// （lab/capture-scanner-hello.sh，向量在 testdata/nmap-*.hex）。这些指纹同时满足一个条件：没有 SNI、没有 ALPN，
// 所以与任何浏览器、sing-box、mihomo、v2ray 一类的客户端（必带 SNI，REALITY 与 WS+TLS 都靠它选站）不会相同。
// 形状规则已经覆盖的（套件枚举、TLS 1.1 及以下）不再重复列出；测试保证表里每一项都是形状规则漏掉的。
var knownScanners = map[string]string{
	"t13i130500_f6a34bea2645_193c2c6852e3": ToolNmap,
	"t13i781000_ab95583b6d39_d41ae481755e": ToolNmap,
	"t12i050100_7f27215065b1_e5744cedd59f": ToolNmap,
	"t12i040300_058957366436_c54f48fd7c65": ToolNmap,
}

// Classify 判断一个 ClientHello 是否来自已知的扫描工具。只会命中显式列出的指纹或 structural 里的两条形状规则，
// 其余一律放过：宁可漏掉，也不能把真实用户当成扫描器。
func Classify(h *Hello) Verdict {
	if h == nil {
		return Verdict{}
	}
	if tool, ok := knownScanners[h.JA4()]; ok {
		return Verdict{Tool: tool, Rule: RuleExact}
	}
	return structural(h)
}

// structural 是只看形状的两条规则：无 SNI 无 ALPN 的套件枚举，以及协商上限不超过 TLS 1.1 的无 SNI 无 ALPN 的 hello。
func structural(h *Hello) Verdict {
	if h.HasSNI || len(h.ALPN) > 0 {
		return Verdict{}
	}
	ciphers, exts := 0, 0
	for _, c := range h.Ciphers {
		if !IsGREASE(c) {
			ciphers++
		}
	}
	for _, e := range h.Extensions {
		if !IsGREASE(e) {
			exts++
		}
	}
	if ciphers >= enumMinCiphers && exts <= enumMaxExts {
		return Verdict{Tool: ToolEnumScan, Rule: RuleStructural}
	}
	if h.Version <= legacyMaxVersion && h.Version != 0 {
		return Verdict{Tool: ToolLegacy, Rule: RuleStructural}
	}
	return Verdict{}
}

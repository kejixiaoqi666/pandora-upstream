package ipintel

import "strings"

// Kind 是来源网络的性质。策略只对 datacenter 和 scanner 动手（见 docs/node-defense/DESIGN.md §3），
// 其余都是「正常起点」，所以分类宁可判成 unknown 也不乱猜：unknown 不会被处置，误判成 datacenter 会。
type Kind string

const (
	KindUnknown    Kind = "unknown"    // 查到了 ASN 但没有任何可靠线索，或根本查不到
	KindPrivate    Kind = "private"    // 本机、内网、保留地址
	KindDatacenter Kind = "datacenter" // 机房、云、托管
	KindScanner    Kind = "scanner"    // 公开的研究型扫描器
	KindTor        Kind = "tor"        // Tor 出口（共享出口，背后可能是真人，所以不自动处置，只留给人和策略看）
	KindEducation  Kind = "education"  // 教育科研网
	KindMobile     Kind = "mobile"     // 移动运营商
	KindISP        Kind = "isp"        // 固网运营商（住宅宽带为主，网段里可能混有机房客户）
)

// Confidence 是判断的把握。enforce 级别的策略应只认 High：名字里带「IDC」的运营商子网这类只给 Medium。
type Confidence string

const (
	ConfHigh   Confidence = "high"   // 厂商清单或多路来源一致
	ConfMedium Confidence = "medium" // 单一来源的关键词或 ip2region 的判断
	ConfLow    Confidence = "low"    // 只有弱线索（目前没有用到，留给以后的来源）
)

// Input 是分类要的全部事实。Found 为假表示 ASN 表里没有这个地址。GeoKind / GeoCountry 来自 ip2region（geoip 包），
// 为空表示没有那份数据。
type Input struct {
	Found      bool
	ASN        uint32
	ASName     string
	Country    string // ASN 表里的国家码
	GeoKind    string // geoip.NetworkKind 的字符串："residential" "datacenter" "education" "mobile" "loopback" "private" 或空
	GeoCountry string // ip2region 给的国家名（中文）或空
	GeoRegion  string // ip2region 给的省 / 特别行政区（中文）或空；ASN 表把港澳台也记成 CN，要靠它纠正
	// 前缀名单（DEF-307，prefixlists.go）：Tor 为真表示地址在 Tor 出口名单里；CloudList 是命中的云厂商名单名（如 "aws"），没命中为空。
	Tor       bool
	CloudList string
}

// Class 是分类结果。Evidence 是稳定的短码，给后台与审计展示「为什么」。
type Class struct {
	Kind       Kind
	Confidence Confidence
	Domestic   bool // 中国大陆（ASN 表国家码 CN，或表里没有时 ip2region 说是中国）；港澳台不算
	ASN        uint32
	ASName     string
	Country    string
	Evidence   []string
}

// 厂商词：AS 名里按「词」匹配（以非字母数字切开，词等于或以它开头）。只收云与托管厂商，别收运营商。
var datacenterVendors = []string{
	"ALIBABA", "ALICLOUD", "AMAZON", "AWS", "AZURE", "MICROSOFT", "GOOGLE", "ORACLE", "TENCENT", "HWCSNET",
	"BAIDU", "UCLOUD", "UCLOUDNET", "KSYUN", "KINGSOFT", "JDCLOUD", "VOLCENGINE", "BYTEDANCE", "CTCLOUD", "QCLOUD",
	"DIGITALOCEAN", "LINODE", "VULTR", "CHOOPA", "OVH", "HETZNER", "SCALEWAY", "LEASEWEB", "IONOS", "CONTABO",
	"RACKSPACE", "SOFTLAYER", "IBM-CLOUD", "BUYVM", "FRANTECH", "COLOCROSSING", "QUADRANET", "PSYCHZ", "ZENLAYER",
	"CLOUDFLARE", "AKAMAI", "FASTLY", "M247", "DATACAMP", "CDN77", "STACKPATH", "EQUINIX", "NETCUP",
}

// 通用词：整词等于，或词以 IDC 结尾（如 SCIDC）。
var datacenterWords = []string{"IDC", "HOSTING", "CLOUD", "VPS", "COLO", "COLOCATION", "DATACENTER", "DATACENTRE", "SERVERS", "DEDICATED"}

// 研究型扫描器。只收「名字就是这个机构」的 AS。
var scannerVendors = []string{"CENSYS", "SHADOWSERVER", "ONYPHE", "DRIFTNET", "ALPHASTRIKE", "BINARYEDGE", "STRETCHOID", "SHODAN", "LEAKIX", "CRIMINALIP", "RECYBER"}

var educationWords = []string{"CERNET", "CSTNET", "EDU", "UNIVERSITY", "ACADEMIC", "ACADEMY", "SCHOOL", "RESEARCH"}

var mobileWords = []string{"CMNET", "MOBILE", "CELLULAR", "WIRELESS", "LTE"}

// 中国固网运营商词。运营商网段里混有机房客户，所以只判 isp，从不判 residential。
var ispWords = []string{"CHINANET", "CHINATELECOM", "CHINA169", "CNCGROUP", "UNICOM", "CTTNET", "CUII"}

// Classify 按固定优先级判断：私有地址 → 扫描器 → 厂商机房 → ip2region 机房 → 教育 → 通用机房词 → 移动 → 运营商 → 未知。
// 先判机房再判运营商：CMNET-SCIDC（四川移动互联网数据中心）带 CMNET 也带 IDC，是机房。
func Classify(in Input) Class {
	c := Class{Kind: KindUnknown, ASN: in.ASN, ASName: in.ASName, Country: in.Country}
	// 港澳台不算国内：ip2region 把香港记成「中国|香港特别行政区」，而 ASN 表里阿里云香港等段仍是 CN，
	// 所以只要 ip2region 的国家或省份落在港澳台就压过 ASN 表的国家码。
	inHkMoTw := hkMoTw(in.GeoCountry) || hkMoTw(in.GeoRegion)
	// 物理位置压过 ASN 注册国：归属地库（多数表决后）明确说在国外的，不算国内（阿里云美国段 ASN 记 CN，但机房在美国）。
	geoForeign := in.GeoCountry != "" && !strings.Contains(in.GeoCountry, "中国")
	c.Domestic = !inHkMoTw && !geoForeign && (in.Country == "CN" || (!in.Found && strings.Contains(in.GeoCountry, "中国")))

	if in.GeoKind == "loopback" || in.GeoKind == "private" {
		c.Kind, c.Confidence, c.Evidence = KindPrivate, ConfHigh, []string{"geo:" + in.GeoKind}
		return c
	}
	toks := tokens(in.ASName)

	if hit := matchVendor(toks, scannerVendors); hit != "" && in.Found {
		return set(c, KindScanner, ConfHigh, "asn_name:"+hit)
	}
	if in.Tor {
		return set(c, KindTor, ConfHigh, "list:tor_exit")
	}
	if hit := matchVendor(toks, datacenterVendors); hit != "" && in.Found {
		ev := []string{"asn_vendor:" + hit}
		if in.GeoKind == "datacenter" {
			ev = append(ev, "geo:datacenter")
		}
		return set(c, KindDatacenter, ConfHigh, ev...)
	}
	if in.GeoKind == "datacenter" {
		// ip2region 按 ISP 名里的厂商词判的机房；ASN 表没有它，或 ASN 名看不出来：单一来源，中等把握。
		return set(c, KindDatacenter, ConfMedium, "geo:datacenter")
	}
	if in.CloudList != "" {
		// 云厂商公布的地址段：AS 名里没有厂商词（地址租给了客户）也是机房，但只是一路来源，中等把握。
		return set(c, KindDatacenter, ConfMedium, "list:"+in.CloudList)
	}
	if hit := matchWord(toks, educationWords); hit != "" && in.Found {
		return set(c, KindEducation, ConfMedium, "asn_name:"+hit)
	}
	if in.GeoKind == "education" {
		return set(c, KindEducation, ConfMedium, "geo:education")
	}
	if hit := matchDatacenterWord(toks); hit != "" && in.Found {
		return set(c, KindDatacenter, ConfMedium, "asn_word:"+hit)
	}
	if in.Found && hasBigram(toks, "DATA", "CENTER", "CENTRE") {
		return set(c, KindDatacenter, ConfMedium, "asn_word:DATA_CENTER")
	}
	if hit := matchWord(toks, mobileWords); hit != "" && in.Found {
		return set(c, KindMobile, ConfMedium, "asn_name:"+hit)
	}
	if in.GeoKind == "mobile" {
		return set(c, KindMobile, ConfMedium, "geo:mobile")
	}
	if hit := matchWord(toks, ispWords); hit != "" && in.Found {
		return set(c, KindISP, ConfMedium, "asn_name:"+hit)
	}
	if in.GeoKind == "residential" {
		return set(c, KindISP, ConfMedium, "geo:residential")
	}
	return c // unknown：Confidence 与 Evidence 留空
}

func set(c Class, k Kind, conf Confidence, ev ...string) Class {
	c.Kind, c.Confidence, c.Evidence = k, conf, ev
	return c
}

func hkMoTw(s string) bool {
	return strings.Contains(s, "香港") || strings.Contains(s, "澳门") || strings.Contains(s, "台湾")
}

// tokens 把 AS 名按非字母数字切成大写的词。
func tokens(name string) []string {
	return strings.FieldsFunc(strings.ToUpper(name), func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}

// matchVendor：词等于厂商词；厂商词长度 ≥ 6 时，词以它开头也算（ALIBABA 命中 ALIBABACLOUD）。短厂商词（OVH、AWS、M247）只认整词，
// 免得误中无关的长词。
func matchVendor(toks, vendors []string) string {
	for _, t := range toks {
		for _, v := range vendors {
			if t == v || (len(v) >= 6 && strings.HasPrefix(t, v)) {
				return v
			}
		}
	}
	return ""
}

func matchWord(toks, words []string) string {
	for _, t := range toks {
		for _, w := range words {
			if t == w {
				return w
			}
		}
	}
	return ""
}

// matchDatacenterWord：整词等于通用机房词，或词以 IDC 结尾且长度 > 3（SCIDC、BJIDC）。
func matchDatacenterWord(toks []string) string {
	for _, t := range toks {
		for _, w := range datacenterWords {
			if t == w {
				return w
			}
		}
		if len(t) > 3 && strings.HasSuffix(t, "IDC") {
			return "IDC"
		}
	}
	return ""
}

func hasBigram(toks []string, first string, seconds ...string) bool {
	for i := 0; i+1 < len(toks); i++ {
		if toks[i] != first {
			continue
		}
		for _, s := range seconds {
			if toks[i+1] == s {
				return true
			}
		}
	}
	return false
}

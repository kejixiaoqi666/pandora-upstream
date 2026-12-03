package geoip

// 国家归属的多数表决：纯真（qqwry）、ip2region、外部 DB-IP 三路各给一票。
// 规则（用户 2026-11-22 定）：纯真为主，其余库按多数纠正；平票以「其他库」为准；
// 纯真只让出国家与地区，归属单位等其他字段（学校、科研院所、机房名）仍照纯真原样展示，不在这里动。
// 港澳台与大陆在表决里都算「中国」（它们的区别由省份字段体现，Classify 另有港澳台判断）。

import (
	"net/netip"
	"sort"
	"strings"
)

// countryNames 是中文国家名 → ISO 码（常见的足够覆盖机房与代理来源；没收的国家按原文比较）。
var countryNames = map[string]string{
	"中国": "CN", "香港": "CN", "澳门": "CN", "台湾": "CN",
	"美国": "US", "日本": "JP", "韩国": "KR", "新加坡": "SG", "英国": "GB", "德国": "DE", "法国": "FR", "荷兰": "NL",
	"俄罗斯": "RU", "加拿大": "CA", "澳大利亚": "AU", "印度": "IN", "马来西亚": "MY", "泰国": "TH", "越南": "VN",
	"印度尼西亚": "ID", "菲律宾": "PH", "土耳其": "TR", "意大利": "IT", "西班牙": "ES", "瑞典": "SE", "瑞士": "CH",
	"波兰": "PL", "乌克兰": "UA", "巴西": "BR", "阿根廷": "AR", "墨西哥": "MX", "南非": "ZA", "阿联酋": "AE",
	"以色列": "IL", "爱尔兰": "IE", "芬兰": "FI", "挪威": "NO", "丹麦": "DK", "奥地利": "AT", "比利时": "BE",
	"捷克": "CZ", "罗马尼亚": "RO", "保加利亚": "BG", "立陶宛": "LT", "拉脱维亚": "LV", "爱沙尼亚": "EE",
	"卢森堡": "LU", "葡萄牙": "PT", "希腊": "GR", "匈牙利": "HU", "哈萨克斯坦": "KZ", "柬埔寨": "KH", "孟加拉国": "BD",
	"巴基斯坦": "PK", "智利": "CL", "哥伦比亚": "CO", "新西兰": "NZ", "埃及": "EG", "沙特阿拉伯": "SA", "伊朗": "IR",
}

// codeNames 是 ISO 码 → 展示用的中文国家名（港澳台的码都是 CN，展示「中国」）。
var codeNames = func() map[string]string {
	m := map[string]string{}
	for n, c := range countryNames {
		if c == "CN" && n != "中国" {
			continue
		}
		m[c] = n
	}
	return m
}()

// countryPrefixes 按长度从长到短排，纯真的「国家」段常是国名与地名连写（「美国加利福尼亚州」），按前缀认。
var countryPrefixes = func() []string {
	out := make([]string, 0, len(countryNames))
	for n := range countryNames {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}()

// 纯真对国内地址只写省市（「浙江省杭州市」「内蒙古呼和浩特市」），没有「中国」二字，认这些词当国内。
var cnRegionMarks = []string{"省", "自治区", "特别行政区", "内蒙古", "广西", "西藏", "宁夏", "新疆", "北京", "天津", "上海", "重庆"}

// CountryKey 把一段国家文本归成比较用的键：认得的国家给 ISO 码，认不得的给原文，空文本给空串（弃权）。
func CountryKey(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) == 2 && s == strings.ToUpper(s) {
		if s == "HK" || s == "MO" || s == "TW" {
			return "CN"
		}
		return s
	}
	for _, p := range countryPrefixes {
		if strings.HasPrefix(s, p) {
			return countryNames[p]
		}
	}
	for _, m := range cnRegionMarks {
		if strings.Contains(s, m) {
			return "CN"
		}
	}
	return ""
}

// CountryName 返回一个键对应的中文国家名；不认识的键原样返回。
func CountryName(key string) string {
	if n, ok := codeNames[key]; ok {
		return n
	}
	return key
}

// Verdict 是一次表决的结果。
type Verdict struct {
	Key  string // 胜出的国家键
	By   string // 胜出的依据："一致"（两路及以上相同）或某一路的名字
	Note string // 一行说明各路各说了什么，给后台对账
}

// ArbitrateCountry 在纯真、ip2region、外部库三路国家键里选一个。空键弃权。
// 两个其他库一致 → 它们赢（含压过纯真）；纯真与任一其他库一致 → 它赢；否则平票，以其他库为准（ip2region 优先于外部库）；
// 其他库都没有票时才用纯真。
func ArbitrateCountry(qq, i2r, ext string) Verdict {
	note := "纯真:" + orDash(qq) + " ip2region:" + orDash(i2r) + " DB-IP:" + orDash(ext)
	switch {
	case i2r != "" && i2r == ext:
		return Verdict{Key: i2r, By: "其他库一致", Note: note}
	case qq != "" && (qq == i2r || qq == ext):
		return Verdict{Key: qq, By: "纯真与其他库一致", Note: note}
	case i2r != "":
		return Verdict{Key: i2r, By: "ip2region", Note: note}
	case ext != "":
		return Verdict{Key: ext, By: "DB-IP", Note: note}
	case qq != "":
		return Verdict{Key: qq, By: "纯真", Note: note}
	}
	return Verdict{Note: note}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// AreaLookup 是纯真库给表决用的那一小块能力（qqwry.DB 满足）。
type AreaLookup interface {
	LookupArea(addr netip.Addr) string
}

// UseQQWry 接上纯真库（可选）参与国家表决；只在装配时调一次。
func (r *Resolver) UseQQWry(q AreaLookup) {
	if r != nil && q != nil {
		r.qq = q
	}
}

// arbitrate 用三路国家表决结果纠正 base（已是 ip2region 加外部库补缺的合并结果）。i2r 是 ip2region 自己给的国家键，
// 要在补缺之前取，免得外部库补进来的国家被算成两票。各路一致时不动、不留说明；有分歧才记一行说明。
func (r *Resolver) arbitrate(addr netip.Addr, base Location, i2r string) Location {
	if r.qq == nil {
		return base // 没有纯真就是 ip2region 对外部库，外部库只补缺、不改（平票以 ip2region 为准），无需再查一次外部库
	}
	var qqKey, extKey string
	var x ExtLocation
	if r.qq != nil {
		qqKey = CountryKey(r.qq.LookupArea(addr))
	}
	if r.ext != nil {
		x = r.ext.Lookup(addr)
		extKey = CountryKey(x.CountryCode)
	}
	if qqKey == "" && extKey == "" {
		return base // 只有 ip2region 一路，没有可表决的
	}
	v := ArbitrateCountry(qqKey, i2r, extKey)
	if v.Key == "" {
		return base
	}
	if (qqKey == "" || qqKey == v.Key) && (i2r == "" || i2r == v.Key) && (extKey == "" || extKey == v.Key) {
		// 各路一致，只在国家为空（ip2region 与外部库都没给）时由纯真补上
		if base.Country != "" {
			return base
		}
	} else {
		base.CountryNote = v.Note + " → " + CountryName(v.Key) + "（" + v.By + "）"
	}
	if CountryKey(base.Country) == v.Key {
		return base
	}
	base.Country = CountryName(v.Key)
	base.Region, base.City = "", ""
	if extKey == v.Key {
		base.Region, base.City = x.Region, x.City
	}
	base.Display = joinDisplay(base)
	return base
}

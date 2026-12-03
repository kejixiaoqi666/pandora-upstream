package service

// 服务器地区的规整：库里分开存国家代码（ISO 3166-1 两位）与城市（迁移 00189，显示规范「旗 + MY 马来西亚」）。
// 后台录入与接入时按 IP 识别的结果都经这里规整再存；识别口径与迁移 00189 的一次性回填相同，
// 三张表逐条一致（TestServerRegionTablesMatchMigration 钉住），改一边就改另一边。

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	serverCityMax = 64
	// serverRegionSeps 是城市部分首尾要去掉的分隔符
	serverRegionSeps          = " ,，、·・-/|:："
	serverRegionUnknownMsg    = "认不出国家或地区：填两位代码或国家名，后面可以跟城市，例如「MY 吉隆坡」"
	serverRegionCodeMsg       = "填两位国家或地区代码，例如 MY"
	serverCityNeedsCodeMsg    = "先填国家或地区代码再填城市"
	serverControlCharsMessage = "不能包含控制字符"
)

// serverISOCodes 是 ISO 3166-1 正式分配的两位代码（与迁移 00189 的 iso 一致）；UK 另记成 GB。
var serverISOCodes = func() map[string]bool {
	out := map[string]bool{}
	for _, c := range strings.Fields("AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW") {
		out[c] = true
	}
	return out
}()

// serverRegionNames 是国家 / 地区名（小写）→ 代码，与迁移 00189 的 names 逐条一致。
var serverRegionNames = map[string]string{
	"香港": "HK", "中国香港": "HK", "中国 香港": "HK", "香港特别行政区": "HK", "中国香港特别行政区": "HK", "中国 香港特别行政区": "HK", "hong kong": "HK", "hongkong": "HK", "hong kong sar": "HK", "china hong kong": "HK",
	"澳门": "MO", "澳門": "MO", "中国澳门": "MO", "中国 澳门": "MO", "澳门特别行政区": "MO", "中国 澳门特别行政区": "MO", "macau": "MO", "macao": "MO", "china macau": "MO", "china macao": "MO",
	"台湾": "TW", "臺灣": "TW", "中国台湾": "TW", "中国 台湾": "TW", "台湾省": "TW", "中国 台湾省": "TW", "taiwan": "TW", "china taiwan": "TW",
	"中国": "CN", "中国大陆": "CN", "中华人民共和国": "CN", "china": "CN", "mainland china": "CN",
	"日本": "JP", "japan": "JP",
	"新加坡": "SG", "singapore": "SG",
	"韩国": "KR", "南韩": "KR", "大韩民国": "KR", "korea": "KR", "south korea": "KR", "republic of korea": "KR",
	"美国": "US", "美利坚合众国": "US", "united states": "US", "united states of america": "US", "usa": "US", "us": "US",
	"英国": "GB", "united kingdom": "GB", "great britain": "GB", "britain": "GB", "uk": "GB",
	"德国": "DE", "germany": "DE",
	"法国": "FR", "france": "FR",
	"荷兰": "NL", "netherlands": "NL", "the netherlands": "NL", "holland": "NL",
	"加拿大": "CA", "canada": "CA",
	"澳大利亚": "AU", "澳洲": "AU", "australia": "AU",
	"马来西亚": "MY", "malaysia": "MY",
	"泰国": "TH", "thailand": "TH",
	"越南": "VN", "vietnam": "VN", "viet nam": "VN",
	"菲律宾": "PH", "philippines": "PH",
	"印度尼西亚": "ID", "印尼": "ID", "indonesia": "ID",
	"印度": "IN", "india": "IN",
	"俄罗斯": "RU", "russia": "RU", "russian federation": "RU",
	"土耳其": "TR", "turkey": "TR", "turkiye": "TR",
	"阿联酋": "AE", "阿拉伯联合酋长国": "AE", "united arab emirates": "AE", "uae": "AE",
	"巴西": "BR", "brazil": "BR",
	"意大利": "IT", "italy": "IT",
	"西班牙": "ES", "spain": "ES",
	"瑞士": "CH", "switzerland": "CH",
	"瑞典": "SE", "sweden": "SE",
	"波兰": "PL", "poland": "PL",
	"芬兰": "FI", "finland": "FI",
	"爱尔兰": "IE", "ireland": "IE",
	"奥地利": "AT", "austria": "AT",
	"比利时": "BE", "belgium": "BE",
	"挪威": "NO", "norway": "NO",
	"丹麦": "DK", "denmark": "DK",
	"捷克": "CZ", "czechia": "CZ", "czech republic": "CZ",
	"罗马尼亚": "RO", "romania": "RO",
	"保加利亚": "BG", "bulgaria": "BG",
	"卢森堡": "LU", "luxembourg": "LU",
	"葡萄牙": "PT", "portugal": "PT",
	"乌克兰": "UA", "ukraine": "UA",
	"哈萨克斯坦": "KZ", "kazakhstan": "KZ",
	"以色列": "IL", "israel": "IL",
	"沙特阿拉伯": "SA", "沙特": "SA", "saudi arabia": "SA",
	"南非": "ZA", "south africa": "ZA",
	"新西兰": "NZ", "new zealand": "NZ",
	"墨西哥": "MX", "mexico": "MX",
	"阿根廷": "AR", "argentina": "AR",
	"智利": "CL", "chile": "CL",
	"柬埔寨": "KH", "cambodia": "KH",
	"蒙古": "MN", "mongolia": "MN",
	"巴基斯坦": "PK", "pakistan": "PK",
	"孟加拉国": "BD", "孟加拉": "BD", "bangladesh": "BD",
	"埃及": "EG", "egypt": "EG",
	"尼日利亚": "NG", "nigeria": "NG",
}

// serverSubdivisions 是各国常见的一级行政区英文名（小写），与迁移 00189 的 subdivisions 逐条一致：
// 「国家 州 城市」里去掉州，城市才是城市。
var serverSubdivisions = map[string][]string{
	"US": {"alabama", "alaska", "arizona", "arkansas", "california", "colorado", "connecticut", "delaware", "florida", "georgia", "hawaii", "idaho", "illinois", "indiana", "iowa", "kansas", "kentucky", "louisiana", "maine", "maryland", "massachusetts", "michigan", "minnesota", "mississippi", "missouri", "montana", "nebraska", "nevada", "new hampshire", "new jersey", "new mexico", "new york", "north carolina", "north dakota", "ohio", "oklahoma", "oregon", "pennsylvania", "rhode island", "south carolina", "south dakota", "tennessee", "texas", "utah", "vermont", "virginia", "washington", "west virginia", "wisconsin", "wyoming", "district of columbia"},
	"CA": {"ontario", "quebec", "british columbia", "alberta", "manitoba", "saskatchewan", "nova scotia", "new brunswick", "newfoundland and labrador", "prince edward island", "northwest territories", "yukon", "nunavut"},
	"AU": {"new south wales", "victoria", "queensland", "western australia", "south australia", "tasmania", "australian capital territory", "northern territory"},
	"GB": {"england", "scotland", "wales", "northern ireland"},
	"DE": {"baden-wurttemberg", "bavaria", "berlin", "brandenburg", "bremen", "hamburg", "hesse", "lower saxony", "mecklenburg-vorpommern", "north rhine-westphalia", "rhineland-palatinate", "saarland", "saxony", "saxony-anhalt", "schleswig-holstein", "thuringia"},
	"NL": {"north holland", "south holland", "utrecht", "flevoland", "gelderland", "groningen", "friesland", "drenthe", "overijssel", "limburg", "north brabant", "zeeland"},
	"FR": {"ile-de-france", "auvergne-rhone-alpes", "hauts-de-france", "grand est", "occitanie", "occitania", "nouvelle-aquitaine", "normandy", "normandie", "brittany", "bretagne", "pays de la loire", "centre-val de loire", "corsica"},
	"JP": {"tokyo", "osaka", "kanagawa", "saitama", "chiba", "aichi", "fukuoka", "hokkaido", "hyogo", "kyoto"},
	"KR": {"seoul", "gyeonggi-do", "gyeonggi", "incheon", "busan"},
	"MY": {"selangor", "johor", "penang", "kuala lumpur"},
	"IN": {"maharashtra", "karnataka", "tamil nadu", "telangana", "haryana", "delhi", "national capital territory of delhi"},
}

// serverRegion 是一台服务器的地区：Code 为 nil 表示没有（这时 City 必为空串，库里 servers_region_shape 钉住）。
type serverRegion struct {
	Code *string
	City string
}

// serverValidRegionCode 报告 code（已大写）是不是正式的两位代码。
func serverValidRegionCode(code string) bool {
	return serverISOCodes[code]
}

// serverHasControl 报告文本里有没有控制字符（含 NUL、换行、制表）。
func serverHasControl(v string) bool {
	return strings.IndexFunc(v, unicode.IsControl) >= 0
}

// serverRuneIsAlnum 是 ASCII 字母或数字：英文名后面紧跟它就不算词边界（India 不吃 Indiana）。
func serverRuneIsAlnum(r rune) bool {
	return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// serverPrefixLen 在 s 开头找 name（小写）：不分大小写、英文名要落在词边界；匹配时返回 name 的字数，否则 0。
func serverPrefixLen(s []rune, name string) int {
	n := utf8.RuneCountInString(name)
	if len(s) < n || strings.ToLower(string(s[:n])) != name {
		return 0
	}
	last, _ := utf8.DecodeLastRuneInString(name)
	if serverRuneIsAlnum(last) && len(s) > n && serverRuneIsAlnum(s[n]) {
		return 0
	}
	return n
}

// serverAllHan 报告每一段都含汉字（U+4E00–U+9FFF，与迁移同一范围）。
func serverAllHan(tokens []string) bool {
	for _, t := range tokens {
		if strings.IndexFunc(t, func(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }) < 0 {
			return false
		}
	}
	return true
}

// parseServerRegion 把一段地区文本（两位代码、中文名、英文名，或「国家 州 城市」）规整成 (代码, 城市)；
// 认不出国家返回 ("", "")。步骤与迁移 00189 的回填相同：
//  1. 空白（Unicode 空白，含不换行空格、全角空格）折成一个空格；第一个词是两位正式代码（UK 记 GB）→ 代码，后面是城市部分；
//  2. 否则按国家 / 地区名取最长前缀（英文不分大小写、要落在词边界）；
//  3. 城市部分去掉首尾分隔符。第一个词就是代码时后面照写的整段就是城市，不再动
//     （「US New York City」→ New York City，「CN 广东省 深圳市」→ 广东省 深圳市）；国家是按名字认出来的：
//     每段都含汉字且不止一段时只留最后一段（「中国 广东省 深圳市」→ 深圳市），否则去掉打头的州 / 省英文名
//     （后面还有字时；「California Los Angeles」→ Los Angeles）；
//  4. 城市就是国家本身（「Hong Kong」「SG Singapore」）时不存；超过 64 字截断。
func parseServerRegion(raw string) (string, string) {
	words := strings.Fields(raw)
	if len(words) == 0 {
		return "", ""
	}
	s := strings.Join(words, " ")
	var code, rest string
	codeGiven := false
	if first := strings.ToUpper(words[0]); len(first) == 2 && first[0] >= 'A' && first[0] <= 'Z' && first[1] >= 'A' && first[1] <= 'Z' {
		c := first
		if c == "UK" {
			c = "GB"
		}
		if serverValidRegionCode(c) {
			code, rest, codeGiven = c, strings.Join(words[1:], " "), true
		}
	}
	if code == "" {
		rs := []rune(s)
		best := 0
		for name, c := range serverRegionNames {
			if n := serverPrefixLen(rs, name); n > best {
				best, code = n, c
			}
		}
		if code == "" {
			return "", ""
		}
		rest = string(rs[best:])
	}
	rest = strings.Trim(rest, serverRegionSeps)
	switch tokens := strings.Split(rest, " "); {
	case codeGiven:
		// 首词是代码：后面照写的整段就是城市，不去州名、不只留最后一段（Down 拼回的「代码 城市」再 Up 不丢字）
	case len(tokens) > 1 && serverAllHan(tokens):
		rest = tokens[len(tokens)-1]
	default:
		rs := []rune(rest)
		best := 0
		for _, name := range serverSubdivisions[code] {
			if n := serverPrefixLen(rs, name); n > best && len(rs) > n {
				best = n
			}
		}
		if best > 0 {
			rest = strings.Trim(string(rs[best:]), serverRegionSeps)
		}
	}
	if strings.ToUpper(rest) == code || serverRegionNames[strings.ToLower(rest)] == code {
		rest = ""
	}
	if rs := []rune(rest); len(rs) > serverCityMax {
		rest = strings.TrimSpace(string(rs[:serverCityMax]))
	}
	return code, rest
}

// serverRegionResolve 按后台请求算出服务器的新地区；错误记进 fields（键是请求字段名），这时返回值不可用。
//   - 给了 region_code 或 city（非 nil）就以它们为准：没给的那个沿用 cur；region_code 给空串是清空，
//     没同时给 city 时城市一起清掉；有城市没代码记在 city 上。
//   - 否则看 region 文本：nil 不改；空串清空；其余经 parseServerRegion 识别，认不出记在 region 上（不静默丢掉管理员填的字）。
//
// 第二个返回值表示要不要写。新建时 cur 传零值。
func serverRegionResolve(fields map[string]string, text, code, city *string, cur serverRegion) (serverRegion, bool) {
	if code == nil && city == nil {
		if text == nil {
			return cur, false
		}
		t := strings.TrimSpace(*text)
		switch {
		case serverHasControl(t):
			fields["region"] = serverControlCharsMessage
		case utf8.RuneCountInString(t) > serverRegionMax:
			fields["region"] = "内容过长，最多允许 64 个字符"
		case t == "":
			return serverRegion{}, true
		default:
			c, ct := parseServerRegion(t)
			if c == "" {
				fields["region"] = serverRegionUnknownMsg
				return cur, false
			}
			return serverRegion{Code: &c, City: ct}, true
		}
		return cur, false
	}
	out := cur
	if code != nil {
		c := strings.ToUpper(strings.TrimSpace(*code))
		switch {
		case c == "":
			out.Code = nil
			if city == nil {
				out.City = ""
			}
		case serverValidRegionCode(c):
			out.Code = &c
		default:
			fields["region_code"] = serverRegionCodeMsg
		}
	}
	if city != nil {
		v := strings.TrimSpace(*city)
		switch {
		case serverHasControl(v):
			fields["city"] = serverControlCharsMessage
		case utf8.RuneCountInString(v) > serverCityMax:
			fields["city"] = "内容过长，最多允许 64 个字符"
		default:
			out.City = v
		}
	}
	if _, bad := fields["city"]; !bad && out.Code == nil && out.City != "" {
		if _, codeBad := fields["region_code"]; !codeBad {
			fields["city"] = serverCityNeedsCodeMsg
		}
	}
	return out, true
}

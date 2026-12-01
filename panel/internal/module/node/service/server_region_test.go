package service

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// serverRegionCases 与 db/migrations 的 TestServerRegionBackfill 用同一批输入：迁移回填与之后的 Go 写入要给出同样的结果。
var serverRegionCases = []struct{ in, code, city string }{
	{"MY", "MY", ""},
	{"my kuala lumpur", "MY", "kuala lumpur"},
	{"Malaysia Kuala Lumpur", "MY", "Kuala Lumpur"},
	{"United States California Los Angeles", "US", "Los Angeles"}, // 去掉州，不是 California Los Angeles
	{"united   states  california  los angeles ", "US", "los angeles"},
	{"USA New York", "US", "New York"}, // 只剩州名时留作城市
	{"US, Los Angeles", "US", "Los Angeles"},
	{"Hong Kong", "HK", ""}, // 不能拆成 Hong / Kong
	{"hong kong Kowloon", "HK", "Kowloon"},
	{"HongKong", "HK", ""},
	{"  台湾  台北市 ", "TW", "台北市"},
	{"Taiwan Taipei", "TW", "Taipei"},
	{"中国 台湾省 台北市", "TW", "台北市"},
	{"中国 香港特别行政区 香港", "HK", ""},
	{"中国香港", "HK", ""},
	{"中国 广东省 深圳市", "CN", "深圳市"},
	{"日本东京", "JP", "东京"},
	{"UK London", "GB", "London"},
	{"United Kingdom England London", "GB", "London"},
	{"South Korea Seoul", "KR", "Seoul"},
	{"Korea", "KR", ""},
	{"India", "IN", ""},
	{"Indiana Jones", "", ""}, // India 不吃 Indiana
	{"印度尼西亚 雅加达", "ID", "雅加达"},
	{"SG Singapore", "SG", ""},
	{"Germany Hesse Frankfurt am Main", "DE", "Frankfurt am Main"},
	{"Austria Vienna", "AT", "Vienna"},
	{"日本\u00a0东京", "JP", "东京"}, // 不换行空格与 strings.Fields 同样算空白
	{"US\u00a0Los Angeles", "US", "Los Angeles"},
	{"中国\u3000广东省\u3000深圳市", "CN", "深圳市"},       // 全角空格
	{"US New York City", "US", "New York City"}, // 第一个词是代码：后面照写的就是城市，不去州名
	{"US Washington DC", "US", "Washington DC"},
	{"US California Los Angeles", "US", "California Los Angeles"},
	{"CN 广东省 深圳市", "CN", "广东省 深圳市"},         // 首词是代码：汉字多段也整段留下
	{"Germany Berlin Mitte", "DE", "Mitte"}, // 按国家名认出来的仍去州名
	{"NY", "", ""},                          // 两位字母但不是正式代码
	{"火星 基地", "", ""},
	{"", "", ""},
}

func TestParseServerRegion(t *testing.T) {
	for _, c := range serverRegionCases {
		code, city := parseServerRegion(c.in)
		if code != c.code || city != c.city {
			t.Errorf("parseServerRegion(%q) = %q, %q；want %q, %q", c.in, code, city, c.code, c.city)
		}
	}
	long := "JP " + strings.Repeat("长", 70)
	if code, city := parseServerRegion(long); code != "JP" || city != strings.Repeat("长", 64) {
		t.Errorf("城市应截到 64 字：%q %d", code, len([]rune(city)))
	}
}

// 迁移 00187 的三张表（iso、names、subdivisions）与 Go 的逐条一致。
func TestServerRegionTablesMatchMigration(t *testing.T) {
	raw, err := os.ReadFile("../../../../db/migrations/00187_server_region_code_city.sql")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	section := func(from, to string) string {
		i, j := strings.Index(src, from), strings.Index(src, to)
		if i < 0 || j < i {
			t.Fatalf("迁移里找不到 %s", from)
		}
		return src[i:j]
	}
	pair := regexp.MustCompile(`'([A-Z]{2})=([^']+)'`)

	names := map[string]string{}
	for _, m := range pair.FindAllStringSubmatch(section("names CONSTANT", "subdivisions CONSTANT"), -1) {
		names[m[2]] = m[1]
	}
	if !maps.Equal(names, serverRegionNames) {
		t.Errorf("国家名表不一致：\n迁移 %v\nGo   %v", names, serverRegionNames)
	}

	subs := map[string][]string{}
	for _, m := range pair.FindAllStringSubmatch(section("subdivisions CONSTANT", "seps CONSTANT"), -1) {
		subs[m[1]] = append(subs[m[1]], m[2])
	}
	if !maps.EqualFunc(subs, serverSubdivisions, slices.Equal[[]string]) {
		t.Errorf("州 / 省表不一致：\n迁移 %v\nGo   %v", subs, serverSubdivisions)
	}

	var iso []string
	for _, lit := range regexp.MustCompile(`'([A-Z ]+)'`).FindAllStringSubmatch(section("iso CONSTANT", "names CONSTANT"), -1) {
		iso = append(iso, strings.Fields(lit[1])...)
	}
	if !maps.Equal(setOf(iso), serverISOCodes) || len(iso) != len(serverISOCodes) {
		t.Errorf("代码表不一致：迁移 %d 个，Go %d 个", len(iso), len(serverISOCodes))
	}
	if !strings.Contains(src, "seps CONSTANT text := '"+serverRegionSeps+"'") {
		t.Errorf("分隔符与迁移不一致：%q", serverRegionSeps)
	}
}

func setOf(v []string) map[string]bool {
	out := map[string]bool{}
	for _, s := range v {
		out[s] = true
	}
	return out
}

func TestServerRegionResolve(t *testing.T) {
	str := func(v string) *string { return &v }
	jp := "JP"
	cases := []struct {
		name             string
		text, code, city *string
		cur              serverRegion
		field            string
		wantCode         string
		wantCity         string
		wantWrite        bool
	}{
		{name: "都没给不改", cur: serverRegion{Code: &jp, City: "大阪"}, wantCode: "JP", wantCity: "大阪"},
		{name: "文本识别", text: str("Japan Tokyo Shinjuku"), wantCode: "JP", wantCity: "Shinjuku", wantWrite: true},
		{name: "文本空串清空", text: str("  "), cur: serverRegion{Code: &jp, City: "大阪"}, wantWrite: true},
		{name: "文本认不出", text: str("火星"), field: "region"},
		{name: "文本含控制字符", text: str("JP\x01东京"), field: "region"},
		{name: "文本超长", text: str("JP " + strings.Repeat("a", 62)), field: "region"},
		{name: "显式优先于文本", text: str("火星"), code: str(" my "), city: str("吉隆坡"), wantCode: "MY", wantCity: "吉隆坡", wantWrite: true},
		{name: "只给城市沿用代码", city: str("东京"), cur: serverRegion{Code: &jp, City: "大阪"}, wantCode: "JP", wantCity: "东京", wantWrite: true},
		{name: "清代码连城市", code: str(""), cur: serverRegion{Code: &jp, City: "大阪"}, wantWrite: true},
		{name: "UK 不是正式代码", code: str("UK"), field: "region_code"},
		{name: "有城市没代码", city: str("东京"), field: "city"},
		{name: "城市含控制字符", code: str("JP"), city: str("东\n京"), field: "city"},
		{name: "城市超长", code: str("JP"), city: str(strings.Repeat("长", 65)), field: "city"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fields := map[string]string{}
			got, write := serverRegionResolve(fields, c.text, c.code, c.city, c.cur)
			if c.field != "" {
				if fields[c.field] == "" || len(fields) != 1 {
					t.Fatalf("错误应只标在 %s：%v", c.field, fields)
				}
				return
			}
			if len(fields) > 0 {
				t.Fatalf("不该有错误：%v", fields)
			}
			gotCode := ""
			if got.Code != nil {
				gotCode = *got.Code
			}
			if gotCode != c.wantCode || got.City != c.wantCity || write != c.wantWrite {
				t.Fatalf("got %q %q write=%v；want %q %q write=%v", gotCode, got.City, write, c.wantCode, c.wantCity, c.wantWrite)
			}
		})
	}
}

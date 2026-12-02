package geosite

import (
	"errors"
	"os"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

type tDomain struct {
	typ   uint64
	value string
	attrs []string
}

func encDomain(d tDomain) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, d.typ)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendString(b, d.value)
	for _, a := range d.attrs {
		var ab []byte
		ab = protowire.AppendTag(ab, 1, protowire.BytesType)
		ab = protowire.AppendString(ab, a)
		ab = protowire.AppendTag(ab, 2, protowire.VarintType)
		ab = protowire.AppendVarint(ab, 1)
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendBytes(b, ab)
	}
	return b
}

func encSite(name string, ds ...tDomain) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, name)
	for _, d := range ds {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendBytes(b, encDomain(d))
	}
	// 未知字段（resource_hash = 3）应被跳过
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	b = protowire.AppendBytes(b, []byte{1, 2, 3})
	return b
}

func encList(sites ...[]byte) []byte {
	var b []byte
	for _, s := range sites {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, s)
	}
	return b
}

func TestParseAndExpand(t *testing.T) {
	dat := encList(
		encSite("GOOGLE",
			tDomain{typ: typeDomain, value: "google.com"},
			tDomain{typ: typeFull, value: "www.Google.cn", attrs: []string{"cn"}},
			tDomain{typ: typePlain, value: "googleapis"},
			tDomain{typ: typeRegex, value: `^g\d+\.example$`},
			tDomain{typ: typeDomain, value: "google.com"}, // 重复，展开时去重
		),
		encSite("cn", tDomain{typ: typeDomain, value: "example.cn"}),
	)
	l, err := Parse(dat)
	if err != nil {
		t.Fatal(err)
	}
	if l.Categories() != 2 || l.Domains() != 6 {
		t.Fatalf("分类 %d、条目 %d", l.Categories(), l.Domains())
	}
	e, ok := l.Expand("google", "")
	if !ok {
		t.Fatal("google 应存在（分类名转小写）")
	}
	if len(e.Suffix) != 1 || e.Suffix[0] != "google.com" || len(e.Domain) != 1 || e.Domain[0] != "www.google.cn" || len(e.Keyword) != 1 || e.Regex != 1 {
		t.Fatalf("展开不对：%+v", e)
	}
	e, _ = l.Expand("google", "cn")
	if len(e.Domain) != 1 || len(e.Suffix)+len(e.Keyword) != 0 || e.Regex != 0 {
		t.Fatalf("@cn 只应留带属性的条目：%+v", e)
	}
	if _, ok := l.Expand("nope", ""); ok {
		t.Fatal("不存在的分类应 ok=false")
	}
}

func TestParseRejectsBadData(t *testing.T) {
	cases := map[string][]byte{
		"空":     nil,
		"截断":    encList(encSite("a", tDomain{typ: typeDomain, value: "a.com"}))[:5],
		"未知类型":  encList(encSite("a", tDomain{typ: 9, value: "a.com"})),
		"空域名":   encList(encSite("a", tDomain{typ: typeDomain, value: " "})),
		"无名分类":  encList(encSite("", tDomain{typ: typeDomain, value: "a.com"})),
		"不是 pb": []byte("hello world, this is not protobuf"),
	}
	for name, b := range cases {
		if _, err := Parse(b); !errors.Is(err, ErrBadData) {
			t.Errorf("%s：应报 ErrBadData，得到 %v", name, err)
		}
	}
}

// 真数据（可选）：GEOSITE_REAL_DAT 指向 v2fly 发布的 dlc.dat。
func TestParseReal(t *testing.T) {
	path := os.Getenv("GEOSITE_REAL_DAT")
	if path == "" {
		t.Skip("未设 GEOSITE_REAL_DAT")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("分类 %d，条目 %d", l.Categories(), l.Domains())
	for _, name := range []string{"google", "cn", "geolocation-!cn", "category-ads-all", "openai"} {
		e, ok := l.Expand(name, "")
		t.Logf("%s: ok=%v 完整 %d 后缀 %d 关键字 %d 正则 %d", name, ok, len(e.Domain), len(e.Suffix), len(e.Keyword), e.Regex)
	}
	e, _ := l.Expand("google", "cn")
	t.Logf("google@cn: 完整 %d 后缀 %d", len(e.Domain), len(e.Suffix))
}

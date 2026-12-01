package geosite

import (
	"errors"
	"slices"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

// 以下帮手按 routercommon 的字段号拼一份虚构的 dlc.dat。

func domainEntry(typ uint64, value string, attrs ...string) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, typ)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendString(b, value)
	for _, a := range attrs {
		var attr []byte
		attr = protowire.AppendTag(attr, 1, protowire.BytesType)
		attr = protowire.AppendString(attr, a)
		attr = protowire.AppendTag(attr, 2, protowire.VarintType) // bool_value，解析时跳过
		attr = protowire.AppendVarint(attr, 1)
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendBytes(b, attr)
	}
	return b
}

func site(name string, entries ...[]byte) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, name)
	for _, e := range entries {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendBytes(b, e)
	}
	// 一个不认识的字段，应被跳过
	b = protowire.AppendTag(b, 9, protowire.Fixed32Type)
	b = protowire.AppendFixed32(b, 7)
	return b
}

func list(sites ...[]byte) []byte {
	var b []byte
	for _, s := range sites {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, s)
	}
	return b
}

func TestParseAndExpand(t *testing.T) {
	data := list(
		site("EXAMPLE",
			domainEntry(typeDomain, "Example.com"),
			domainEntry(typeFull, "www.example.net", "cn"),
			domainEntry(typePlain, "examp"),
			domainEntry(typeRegex, `^ex.*\.org$`),
			domainEntry(typeDomain, "example.com"), // 重复，展开后去重
		),
		site("other", domainEntry(typeDomain, "other.example")),
		// 同名分类（大小写不同）合并
		site("example", domainEntry(typeDomain, "example.org", "cn")),
	)
	l, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if l.Categories() != 2 || l.Entries() != 7 {
		t.Fatalf("分类 %d、条目 %d，应 2、7", l.Categories(), l.Entries())
	}
	e, ok := l.Expand("example", "")
	if !ok {
		t.Fatal("example 应存在")
	}
	if !slices.Equal(e.Suffix, []string{"example.com", "example.org"}) || !slices.Equal(e.Domain, []string{"www.example.net"}) ||
		!slices.Equal(e.Keyword, []string{"examp"}) || e.Regex != 1 {
		t.Fatalf("展开结果不对：%+v", e)
	}
	cn, _ := l.Expand("example", "cn")
	if !slices.Equal(cn.Suffix, []string{"example.org"}) || !slices.Equal(cn.Domain, []string{"www.example.net"}) || len(cn.Keyword) != 0 || cn.Regex != 0 {
		t.Fatalf("@cn 只取带属性的条目：%+v", cn)
	}
	if _, ok := l.Expand("missing", ""); ok {
		t.Fatal("不存在的分类 ok 应为 false")
	}
	if only, _ := l.Expand("other", "cn"); !only.Empty() {
		t.Fatal("没有带属性的条目时应为空")
	}
}

func TestParseRejectsBadData(t *testing.T) {
	good := list(site("a", domainEntry(typeDomain, "a.example")))
	cases := map[string][]byte{
		"截断":     good[:len(good)-2],
		"未知类型":   list(site("a", domainEntry(9, "a.example"))),
		"空分类名":   list(site("", domainEntry(typeDomain, "a.example"))),
		"空条目":    list(site("a", domainEntry(typeDomain, " "))),
		"没有任何分类": {},
	}
	for name, b := range cases {
		if _, err := Parse(b); !errors.Is(err, ErrBadData) {
			t.Errorf("%s：应报 ErrBadData，得 %v", name, err)
		}
	}
}

package service

import "testing"

// 条件请求的比较只看值，不看强弱：服务端发 W/"…"，客户端回传可能保留 W/、也可能只回 "…"。
func TestETagMatches(t *testing.T) {
	const weak = `W/"abc123"`
	cases := []struct {
		name   string
		header string
		etag   string
		want   bool
	}{
		{"没有条件头", "", weak, false},
		{"服务端没有校验值", weak, "", false},
		{"原样回传弱校验值", weak, weak, true},
		{"客户端去掉 W/ 只用值", `"abc123"`, weak, true},
		{"服务端发强校验值，客户端回弱", `W/"abc123"`, `"abc123"`, true},
		{"多项里命中一个", `"x", W/"abc123" , "y"`, weak, true},
		{"其它值不命中", `"x", "y"`, weak, false},
		{"星号恒匹配", "*", weak, true},
		{"值不同不命中", `W/"abc124"`, weak, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := etagMatches(c.header, c.etag); got != c.want {
				t.Fatalf("etagMatches(%q, %q) = %v, want %v", c.header, c.etag, got, c.want)
			}
		})
	}
}

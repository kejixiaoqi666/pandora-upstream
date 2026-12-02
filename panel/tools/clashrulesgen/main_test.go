package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestClaudeUnionKeepsMatchTypesAndNormalizesOptions(t *testing.T) {
	seen := map[string]bool{}
	got := claudeUnion("DOMAIN,example.test\nIP-CIDR,192.0.2.0/24,no-resolve", []byte("payload:\n  - DOMAIN,example.test\n  - DOMAIN-SUFFIX,example.test\n  - IP-CIDR,192.0.2.0/24\n  - PROCESS-NAME,ego"), seen)
	if !slices.Equal(got, []string{"DOMAIN,example.test", "IP-CIDR,192.0.2.0/24", "DOMAIN-SUFFIX,example.test"}) {
		t.Fatalf("union = %v", got)
	}
	if extra := convert([]byte("- IP-CIDR,192.0.2.0/24,no-resolve\n- DOMAIN,example.test"), "节点选择", seen); len(extra) != 0 {
		t.Fatalf("相同匹配条件又被分配到通用 AI: %v", extra)
	}
}

// 全量重生成需要固定版本的上游 YAML；即便没有它们，也能检查产物是否保留本地规则及其顺序。
func TestGeneratedClaudeRulesRetainLocalUnion(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "../../internal/module/subscription/render/clash_meta_rules_data.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range file.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			if v.Names[0].Name != "claudeRuleData" {
				continue
			}
			data, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(data, "\n")
			local := claudeUnion(claudeList, nil, map[string]bool{})
			if len(got) < len(local) || !slices.Equal(got[:len(local)], local) || len(claudeUnion(data, nil, map[string]bool{})) != len(got) {
				t.Fatal("内置清单与生成物不一致，或生成物存在重复规则")
			}
			return
		}
	}
	t.Fatal("缺少 claudeRuleData")
}

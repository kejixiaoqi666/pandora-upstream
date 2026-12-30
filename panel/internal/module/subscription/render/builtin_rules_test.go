package render

import (
	"strings"
	"testing"
)

// 内置模板不带站点专属的域名规则：{{rules}}（各格式通用的分流规则）之后只有苹果推送直连（apple_push.go）、国内直连与兜底。
// 仓库公开，某个站点自己的域名不写进模板。
func TestBuiltinTemplatesCarryNoSiteDomainRules(t *testing.T) {
	for name, tc := range map[string]struct {
		tpl  string
		tail []string
	}{
		"clash":     {defaultClashTemplate, []string{"  - GEOIP,CN,DIRECT", "  - MATCH,节点选择"}},
		"surge":     {defaultSurgeTemplate, []string{"GEOIP,CN,DIRECT", "FINAL,节点选择"}},
		"surfboard": {defaultSurfboardTemplate, []string{"GEOIP,CN,DIRECT", "FINAL,节点选择"}},
	} {
		_, tail, ok := strings.Cut(tc.tpl, "{{rules}}\n")
		if !ok {
			t.Fatalf("%s: 模板里没有 {{rules}} 占位", name)
		}
		tail, ok = strings.CutPrefix(tail, applePushTextRules(strings.TrimSuffix(tc.tail[0], "GEOIP,CN,DIRECT"), true))
		if !ok {
			t.Fatalf("%s: {{rules}} 之后应先是苹果推送直连", name)
		}
		if got := strings.Split(strings.TrimRight(tail, "\n"), "\n"); strings.Join(got, "\n") != strings.Join(tc.tail, "\n") {
			t.Errorf("%s: {{rules}} 之后应只有国内直连与兜底，得到 %q", name, got)
		}
	}
}

package service

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

// vectorsDir 是订阅渲染的一致性向量（相对本包目录：service → subscription → module → internal → panel → 仓库根）。
const vectorsDir = "../../../../../nodeapi/vectors/subscription"

// settings 的分流组缺省内容（两组预置）打开以后，经拉取侧的换算渲染出来，必须与 golden 逐字节相同：golden 是 11-30 之前
// 写死两组时的输出，升级上来、迁移 00188 种成开着的站点，订阅内容不能变。上游规则重新生成后这里红，照着改 settings 的缺省。
func TestRuleGroupDefaultsMatchGolden(t *testing.T) {
	var manifest struct {
		ProxyUUID string `json:"proxy_uuid"`
		Renders   []struct {
			Name   string `json:"name"`
			Format string `json:"format"`
			UA     string `json:"ua"`
			Empty  bool   `json:"empty"`
			Tmpl   struct {
				GeositeURLPrefix string `json:"geosite_url_prefix"`
				GeoIPURLPrefix   string `json:"geoip_url_prefix"`
				BlockAds         bool   `json:"block_ads"`
			} `json:"singbox"`
			File string `json:"file"`
		} `json:"renders"`
	}
	readJSON(t, "golden/manifest.json", &manifest)
	var fixtures []struct {
		Name        string         `json:"name"`
		Type        string         `json:"type"`
		Host        string         `json:"host"`
		Port        int            `json:"port"`
		TrafficRate float64        `json:"traffic_rate"`
		Config      map[string]any `json:"config"`
	}
	readJSON(t, "nodes.json", &fixtures)
	if len(manifest.Renders) == 0 || len(fixtures) == 0 {
		t.Fatal("没有读到 golden")
	}

	defaults := settingssvc.DefaultSubscriptionRuleGroups()
	for i := range defaults {
		defaults[i].Enabled = true
	}
	groups := renderRuleGroups(defaults)
	for _, r := range manifest.Renders {
		t.Run(r.Name, func(t *testing.T) {
			var nodes []render.Node
			if !r.Empty {
				readJSON(t, "nodes.json", &fixtures) // 每次重新解码，不共享 Config
				for _, f := range fixtures {
					nodes = append(nodes, render.Node{Name: f.Name, Type: f.Type, Host: f.Host, Port: f.Port, Config: f.Config, TrafficRate: f.TrafficRate})
				}
			}
			body, _, _ := render.RenderRequest(render.Request{
				Format: render.Format(r.Format), Nodes: nodes, ProxyUUID: manifest.ProxyUUID, UA: r.UA,
				Options:    render.Options{Singbox: render.SingboxTemplate(r.Tmpl)},
				RuleGroups: groups,
			})
			want, err := os.ReadFile(filepath.Join(vectorsDir, "golden", r.File))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(body, want) {
				t.Fatalf("%s 与 golden 不同（settings 的分流组缺省内容与渲染器写死时不一致）", r.File)
			}
		})
	}
}

func readJSON(t *testing.T, rel string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(vectorsDir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

// settings 校验用的保留组名、预置标识、规则类型与渲染层同一张表。
func TestRuleGroupContractMatchesRender(t *testing.T) {
	if !slices.Equal(settingssvc.SubscriptionRuleGroupReservedNames, render.ReservedGroupNames) {
		t.Fatalf("保留组名两边不一致：%v / %v", settingssvc.SubscriptionRuleGroupReservedNames, render.ReservedGroupNames)
	}
	if settingssvc.RuleGroupPresetClaude != render.PresetClaude || settingssvc.RuleGroupPresetAntigravity != render.PresetAntigravity {
		t.Fatal("预置标识两边不一致")
	}
	// 每种允许的类型在 Clash Meta 与 Surge 里都写得出来（IP-ASN 只这两种写）
	node := render.Node{Name: "日本", Type: "shadowsocks", Host: "jp.example.test", Port: 8388, Config: map[string]any{"method": "aes-128-gcm"}}
	samples := map[string]string{
		"DOMAIN": "a.example", "DOMAIN-SUFFIX": "b.example", "DOMAIN-KEYWORD": "kw", "IP-CIDR": "198.51.100.0/24", "IP-CIDR6": "2001:db8::/32", "IP-ASN": "64500",
	}
	var rules []string
	for _, kind := range settingssvc.SubscriptionRuleTypes {
		v, ok := samples[kind]
		if !ok {
			t.Fatalf("settings 多了渲染层没测过的类型 %s", kind)
		}
		rules = append(rules, kind+","+v)
	}
	for _, f := range []render.Format{render.FormatClash, render.FormatSurge} {
		body, _, _ := render.RenderRequest(render.Request{Format: f, Nodes: []render.Node{node}, ProxyUUID: "3f1c2b4a-5d6e-4f70-8a9b-0c1d2e3f4a5b",
			RuleGroups: []render.RuleGroup{{Name: "测试组", Rules: rules}}})
		for _, r := range rules {
			if !strings.Contains(string(body), r+",测试组") {
				t.Fatalf("%s 里没写出 %s", f, r)
			}
		}
	}
}

// 只有开着的组交给渲染层；预置标识照搬；一组都没开时是 nil（订阅里没有分流组）。
func TestRenderRuleGroupsOnlyEnabled(t *testing.T) {
	gs := settingssvc.DefaultSubscriptionRuleGroups()
	if got := renderRuleGroups(gs); got != nil {
		t.Fatalf("缺省都关着：%v", got)
	}
	gs[1].Enabled = true
	gs[1].Name = "AG"
	got := renderRuleGroups(gs)
	if len(got) != 1 || got[0].Name != "AG" || got[0].Preset != render.PresetAntigravity || !slices.Equal(got[0].ExcludeCountries, []string{"HK"}) {
		t.Fatalf("got %+v", got)
	}
}

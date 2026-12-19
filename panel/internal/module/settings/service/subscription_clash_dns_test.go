package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"go.yaml.in/yaml/v3"
)

const sampleClashMetaDNS = `enhanced-mode: fake-ip
fake-ip-range: 198.18.0.1/16
default-nameserver: [223.5.5.5, 119.29.29.29]
nameserver: ["https://223.5.5.5/dns-query#DIRECT", "https://1.12.12.12/dns-query#DIRECT"]
fallback: ["https://1.1.1.1/dns-query#节点选择"]
fallback-filter:
  geoip: true
  geoip-code: CN
proxy-server-nameserver: ["https://223.5.5.5/dns-query#DIRECT"]`

// embedLikeRender 照 render.indentClashMetaDNS 与 Clash Meta 模板的 dns 段把存下的内容拼回去，解析出 dns 映射。
func embedLikeRender(t *testing.T, stored string) map[string]any {
	t.Helper()
	lines := strings.Split(stored, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = "  " + l
		}
	}
	doc := "mode: rule\ndns:\n  enable: true\n  ipv6: true\n" + strings.Join(lines, "\n") +
		"\n  proxy-server-nameserver-policy:\n    \"a.example.com\": [\"https://1.1.1.1/dns-query\"]\nproxies: []\n"
	var out struct {
		DNS map[string]any `yaml:"dns"`
	}
	if err := yaml.Unmarshal([]byte(doc), &out); err != nil {
		t.Fatalf("拼进模板后解析失败：%v\n%s", err, doc)
	}
	return out.DNS
}

// 能保存的内容拼进模板后必须还是合法 YAML，dns 下的键值与填的完全一致（审查发现顶格的流式映射过了校验、渲染后整份坏掉）。
func TestNormalizeClashMetaDNSEmbedsIntoTemplate(t *testing.T) {
	cases := map[string]string{
		"块式":     sampleClashMetaDNS,
		"顶格流式映射": `{enhanced-mode: fake-ip, nameserver: ["https://223.5.5.5/dns-query#DIRECT"], proxy-server-nameserver: [a], fallback-filter: {geoip: true}}`,
		"流式跨行":   "{nameserver: [\"https://223.5.5.5/dns-query\"],\n proxy-server-nameserver: [a]}",
		"带标签":    "!!map {nameserver: [a], proxy-server-nameserver: [a]}",
		"整段缩进":   "  nameserver: [a]\n  proxy-server-nameserver: [a]",
		"带注释":    "# 说明\nnameserver:  # 主 DNS\n  - https://223.5.5.5/dns-query\nproxy-server-nameserver: [a]\n# 尾注",
		"多行字符串":  "nameserver: [a]\nproxy-server-nameserver: [a]\nfake-ip-range: |\n  198.18.0.1/16\n\n  x",
		"文档开头":   "---\nnameserver: [a]\nproxy-server-nameserver: [a]",
	}
	for name, text := range cases {
		stored, err := normalizeClashMetaDNS(text)
		if err != nil {
			t.Errorf("%s：被拒：%v", name, err)
			continue
		}
		var want map[string]any
		if err := yaml.Unmarshal([]byte(text), &want); err != nil {
			t.Fatal(err)
		}
		got := embedLikeRender(t, stored)
		if got["enable"] != true || got["ipv6"] != true || got["proxy-server-nameserver-policy"] == nil {
			t.Errorf("%s：模板自己的键丢了：%v\n%s", name, got, stored)
			continue
		}
		for _, k := range []string{"enable", "ipv6", "proxy-server-nameserver-policy"} {
			delete(got, k)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s：拼进模板后内容变了\n存的：%s\n得到：%v\n应是：%v", name, stored, got, want)
		}
	}
}

func TestNormalizeClashMetaDNSAccepts(t *testing.T) {
	got, err := normalizeClashMetaDNS("\r\n" + strings.ReplaceAll(sampleClashMetaDNS, "\n", "\r\n") + "\r\n\r\n")
	if err != nil {
		t.Fatalf("合法内容被拒：%v", err)
	}
	if got != sampleClashMetaDNS {
		t.Fatalf("块式写法应原样保存（只统一换行、去首尾空行），得到 %q", got)
	}
	for _, blank := range []string{"", "  ", "\n\n", "\r\n"} {
		if got, err := normalizeClashMetaDNS(blank); err != nil || got != "" {
			t.Fatalf("空白 %q 应当恢复内置模板，得到 %q %v", blank, got, err)
		}
	}
	if got, _ := normalizeClashMetaDNS(`{nameserver: [a], proxy-server-nameserver: [b]}`); got != "nameserver: [a]\nproxy-server-nameserver: [b]" {
		t.Fatalf("顶格流式映射应存成块式，得到 %q", got)
	}
}

func TestNormalizeClashMetaDNSRejects(t *testing.T) {
	const ok = "nameserver: [a]\nproxy-server-nameserver: [a]"
	cases := map[string]struct{ text, msg string }{
		"缩进不齐":            {"  nameserver: [a]\n proxy-server-nameserver: [a]", "不是合法的 YAML"},
		"带 dns 键":         {"dns:\n  nameserver: [a]", "不要写 dns:"},
		"Tab":             {"nameserver:\n\t- a", "Tab"},
		"坏 YAML":          {"nameserver: [a", "不是合法的 YAML"},
		"不是映射":            {"- a\n- b", "映射"},
		"多份文档":            {ok + "\n---\n" + ok, "只能写一份"},
		"缺 nameserver":    {"proxy-server-nameserver: [a]", "必须写 nameserver"},
		"缺节点解析":           {"nameserver: [a]", "必须写 proxy-server-nameserver"},
		"空 nameserver":    {"nameserver: []\nproxy-server-nameserver: [a]", "nameserver 要写成非空"},
		"nameserver 非列表":  {"nameserver: a\nproxy-server-nameserver: [a]", "nameserver 要写成非空"},
		"列表里套映射":          {"nameserver: [{a: b}]\nproxy-server-nameserver: [a]", "nameserver 要写成非空"},
		"节点解析空串":          {"nameserver: [a]\nproxy-server-nameserver: ['']", "proxy-server-nameserver 要写成非空"},
		"错 enhanced-mode": {"enhanced-mode: tun\n" + ok, "enhanced-mode"},
		"填 enable":        {"enable: true\n" + ok, "enable 由模板"},
		"流式里填 ipv6":       {"{ipv6: false, nameserver: [a], proxy-server-nameserver: [a]}", "ipv6 由模板"},
		"填节点策略":           {ok + "\nproxy-server-nameserver-policy:\n  a.com: [b]", "由面板按伪装域名生成"},
		"重复键":             {ok + "\nnameserver: [b]", "重复"},
		"合并键":             {"<<: {ipv6: false}\n" + ok, "普通的名字"},
		"复杂键":             {"? [a]\n: 1\n" + ok, "普通的名字"},
		"占位":              {"nameserver: [\"{{proxies}}\"]\nproxy-server-nameserver: [a]", "{{"},
		"转义出的占位":          {"nameserver: [\"\\x7b{proxies}}\"]\nproxy-server-nameserver: [a]", "{{"},
		"顶层锚点":            {"&x\n" + ok, "锚点"},
		"超长":              {ok + "\n# " + strings.Repeat("x", ClashMetaDNSMaxBytes), "16 KB"},
	}
	for name, c := range cases {
		_, err := normalizeClashMetaDNS(c.text)
		var e *errs.Error
		if err == nil || !errors.As(err, &e) || e.Code != errs.ValidationFailed || !strings.Contains(e.Fields["clash_meta_dns"], c.msg) {
			t.Errorf("%s：应是含「%s」的 clash_meta_dns 参数错误，得到 %v", name, c.msg, err)
		}
	}
}

// 保存存的是规范写法、读回一致；审计只记长度与摘要不记原文；不合法的不落库也不记审计；清空恢复内置。
func TestSetSubscriptionExtrasClashMetaDNS(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newSubscriptionExtrasService(st, al)
	ctx := context.Background()

	bad := "dns:\n  nameserver: []"
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ClashMetaDNS: &bad}); err == nil {
		t.Fatal("不合法的应当被拒")
	}
	if len(al.entries) != 0 || st.kv[keySubscriptionClashMetaDNS] != nil {
		t.Fatal("被拒的不应落库或记审计")
	}

	flow := `{nameserver: ["https://223.5.5.5/dns-query"], proxy-server-nameserver: [a]}`
	const stored = "nameserver: [\"https://223.5.5.5/dns-query\"]\nproxy-server-nameserver: [a]"
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ClashMetaDNS: &flow}); err != nil {
		t.Fatalf("set: %v", err)
	}
	e, err := s.SubscriptionExtras(ctx)
	if err != nil || e.ClashMetaDNS != stored {
		t.Fatalf("应存规范写法：%q %v", e.ClashMetaDNS, err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("audit count %d", len(al.entries))
	}
	after, _ := al.entries[0].data["after"].(map[string]any)
	before, _ := al.entries[0].data["before"].(map[string]any)
	if _, ok := after[keySubscriptionClashMetaDNS]; ok {
		t.Fatal("审计不应记原文")
	}
	if after[keySubscriptionClashMetaDNS+"_bytes"] != len(stored) || after[keySubscriptionClashMetaDNS+"_sha256"] != clashMetaDNSDigest(stored) {
		t.Fatalf("审计摘要不对：%v", after)
	}
	if before[keySubscriptionClashMetaDNS+"_bytes"] != 0 || before[keySubscriptionClashMetaDNS+"_sha256"] != "" {
		t.Fatalf("改前应是空：%v", before)
	}

	// 换个写法但规范后相同：没有改动，不写审计
	same := stored + "\n"
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ClashMetaDNS: &same}); err != nil || len(al.entries) != 1 {
		t.Fatalf("规范后相同不应再记审计：%v %d", err, len(al.entries))
	}

	empty := "  \n"
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ClashMetaDNS: &empty}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if e, _ := s.SubscriptionExtras(ctx); e.ClashMetaDNS != "" {
		t.Fatalf("清空后应恢复内置：%q", e.ClashMetaDNS)
	}
}

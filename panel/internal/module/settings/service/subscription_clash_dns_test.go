package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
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

func TestNormalizeClashMetaDNSAccepts(t *testing.T) {
	got, err := normalizeClashMetaDNS("\r\n" + strings.ReplaceAll(sampleClashMetaDNS, "\n", "\r\n") + "\r\n\r\n")
	if err != nil {
		t.Fatalf("合法内容被拒：%v", err)
	}
	if got != sampleClashMetaDNS {
		t.Fatalf("应统一成 LF 并去掉首尾空行，得到 %q", got)
	}
	for _, blank := range []string{"", "  ", "\n\n", "\r\n"} {
		if got, err := normalizeClashMetaDNS(blank); err != nil || got != "" {
			t.Fatalf("空白 %q 应当恢复内置模板，得到 %q %v", blank, got, err)
		}
	}
	// 开头注释行不算缩进判定
	if _, err := normalizeClashMetaDNS("# 说明\n" + sampleClashMetaDNS); err != nil {
		t.Fatalf("带注释的内容被拒：%v", err)
	}
}

func TestNormalizeClashMetaDNSRejects(t *testing.T) {
	cases := map[string]string{
		"缩进粘贴":            "  enhanced-mode: fake-ip\n  nameserver: [\"https://223.5.5.5/dns-query\"]",
		"带 dns 键":         "dns:\n  nameserver: [\"https://223.5.5.5/dns-query\"]",
		"Tab":             "nameserver:\n\t- https://223.5.5.5/dns-query",
		"坏 YAML":          "nameserver: [\"https://223.5.5.5/dns-query\"",
		"不是映射":            "- a\n- b",
		"缺 nameserver":    "enhanced-mode: fake-ip",
		"空 nameserver":    "nameserver: []",
		"nameserver 不是列表": "nameserver: https://223.5.5.5/dns-query",
		"错 enhanced-mode": "enhanced-mode: tun\nnameserver: [\"https://223.5.5.5/dns-query\"]",
		"填 enable":        "enable: true\nnameserver: [\"https://223.5.5.5/dns-query\"]",
		"填 ipv6":          "ipv6: false\nnameserver: [\"https://223.5.5.5/dns-query\"]",
		"填节点策略":           "nameserver: [\"https://223.5.5.5/dns-query\"]\nproxy-server-nameserver-policy:\n  a.com: [\"https://1.1.1.1/dns-query\"]",
		"重复键":             "nameserver: [\"https://223.5.5.5/dns-query\"]\nnameserver: [\"https://1.12.12.12/dns-query\"]",
		"占位":              "nameserver: [\"{{proxies}}\"]",
		"超长":              "nameserver: [\"https://223.5.5.5/dns-query\"]\n# " + strings.Repeat("x", ClashMetaDNSMaxBytes),
	}
	for name, text := range cases {
		_, err := normalizeClashMetaDNS(text)
		if err == nil {
			t.Errorf("%s：应当被拒", name)
			continue
		}
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.ValidationFailed || e.Fields["clash_meta_dns"] == "" {
			t.Errorf("%s：应是参数错误，得到 %v", name, err)
		}
	}
}

// 保存、读回、恢复内置；审计只记长度与摘要不记原文；不合法的不落库也不记审计。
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

	text := sampleClashMetaDNS
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ClashMetaDNS: &text}); err != nil {
		t.Fatalf("set: %v", err)
	}
	e, err := s.SubscriptionExtras(ctx)
	if err != nil || e.ClashMetaDNS != sampleClashMetaDNS {
		t.Fatalf("读回不一致：%q %v", e.ClashMetaDNS, err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("audit count %d", len(al.entries))
	}
	after, _ := al.entries[0].data["after"].(map[string]any)
	before, _ := al.entries[0].data["before"].(map[string]any)
	if _, ok := after[keySubscriptionClashMetaDNS]; ok {
		t.Fatal("审计不应记原文")
	}
	if after[keySubscriptionClashMetaDNS+"_bytes"] != len(sampleClashMetaDNS) || after[keySubscriptionClashMetaDNS+"_sha256"] != clashMetaDNSDigest(sampleClashMetaDNS) {
		t.Fatalf("审计摘要不对：%v", after)
	}
	if before[keySubscriptionClashMetaDNS+"_bytes"] != 0 || before[keySubscriptionClashMetaDNS+"_sha256"] != "" {
		t.Fatalf("改前应是空：%v", before)
	}

	empty := "  \n"
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ClashMetaDNS: &empty}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if e, _ := s.SubscriptionExtras(ctx); e.ClashMetaDNS != "" {
		t.Fatalf("清空后应恢复内置：%q", e.ClashMetaDNS)
	}
}

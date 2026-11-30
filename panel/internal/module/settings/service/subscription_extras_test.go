package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func newSubscriptionExtrasService(st *kvStore, al *auditLog) *Service {
	return newService(st, fakeTx{}, nil, nil, al)
}

func TestSubscriptionExtrasDefaultsEmptyStore(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	s := newSubscriptionExtrasService(st, &auditLog{})
	e, err := s.SubscriptionExtras(context.Background())
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if e.InfoNodes || e.ProtocolPrefix {
		t.Fatalf("bools: info=%v prefix=%v", e.InfoNodes, e.ProtocolPrefix)
	}
}

func TestSetSubscriptionExtrasBoolsAudits(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newSubscriptionExtrasService(st, al)
	ctx := context.Background()

	info := true
	prefix := true
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{InfoNodes: &info, ProtocolPrefix: &prefix}); err != nil {
		t.Fatalf("set: %v", err)
	}
	e, err := s.SubscriptionExtras(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !e.InfoNodes || !e.ProtocolPrefix {
		t.Fatalf("read back: info=%v prefix=%v", e.InfoNodes, e.ProtocolPrefix)
	}
	if len(al.entries) != 1 {
		t.Fatalf("audit count %d", len(al.entries))
	}
	ent := al.entries[0]
	if ent.action != auditSubscriptionExtrasChanged || ent.resourceType != auditResourceSettings {
		t.Fatalf("audit: %s %s", ent.action, ent.resourceType)
	}
	before, _ := ent.data["before"].(map[string]any)
	after, _ := ent.data["after"].(map[string]any)
	if len(before) != 2 || len(after) != 2 {
		t.Fatalf("before/after keys: %v %v", before, after)
	}
	if _, ok := before[keySubscriptionInfoNodes]; !ok {
		t.Fatalf("before missing info_nodes")
	}
	if _, ok := before[keySubscriptionProtocolPrefix]; !ok {
		t.Fatalf("before missing protocol_prefix")
	}
}

func TestSetSubscriptionExtrasSameValuesNoExtraAudit(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newSubscriptionExtrasService(st, al)
	ctx := context.Background()

	info := true
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{InfoNodes: &info}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("audit after first: %d", len(al.entries))
	}
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{InfoNodes: &info}); err != nil {
		t.Fatalf("second: %v", err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("audit after noop: %d", len(al.entries))
	}
}

func TestSetSubscriptionExtrasFetchLimit(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newSubscriptionExtrasService(st, al)
	ctx := context.Background()

	lim := 120
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{FetchLimitPerHour: &lim}); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, err := s.SubscriptionFetchLimit(ctx)
	if err != nil {
		t.Fatalf("fetch limit: %v", err)
	}
	if got != 120 {
		t.Fatalf("fetch limit: %d want 120", got)
	}
	if len(al.entries) != 1 {
		t.Fatalf("audit count %d", len(al.entries))
	}

	e, err := s.SubscriptionExtras(ctx)
	if err != nil {
		t.Fatalf("extras: %v", err)
	}
	if e.InfoNodes || e.ProtocolPrefix {
		t.Fatalf("info_nodes should stay false: %+v", e)
	}
}

func TestSetSubscriptionExtrasFetchLimitValidation(t *testing.T) {
	ctx := context.Background()
	s := newSubscriptionExtrasService(&kvStore{kv: map[string]json.RawMessage{}}, &auditLog{})

	zero := 0
	err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{FetchLimitPerHour: &zero})
	assertFieldValidation(t, err, "fetch_limit_per_hour")

	big := 10001
	err = s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{FetchLimitPerHour: &big})
	assertFieldValidation(t, err, "fetch_limit_per_hour")
}

func TestSetSubscriptionExtrasHostRewrites(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newSubscriptionExtrasService(st, al)
	ctx := context.Background()

	rules := []HostRewrite{{Find: " Old.Example.COM ", Replace: "2001:db8::1", Formats: []string{"surge", "surge", "quantumultx"}, Enabled: true, Note: " 备注 "}}
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{HostRewrites: &rules}); err != nil {
		t.Fatalf("set: %v", err)
	}
	e, err := s.SubscriptionExtras(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(e.HostRewrites) != 1 {
		t.Fatalf("rewrites: %+v", e.HostRewrites)
	}
	r := e.HostRewrites[0]
	if r.Find != "old.example.com" || r.Replace != "2001:db8::1" || len(r.Formats) != 2 || r.Note != "备注" {
		t.Fatalf("规范化结果: %+v", r)
	}
	if len(al.entries) != 1 {
		t.Fatalf("audit count %d", len(al.entries))
	}
	// 原样再存一次：没有改动，不写审计
	same := e.HostRewrites
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{HostRewrites: &same}); err != nil {
		t.Fatalf("set same: %v", err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("无改动不应再写审计: %d", len(al.entries))
	}
}

func TestNormalizeHostRewritesRejects(t *testing.T) {
	ok := HostRewrite{Find: "a.example.com", Replace: "b.example.com", Formats: []string{"surge"}, Enabled: true}
	cases := map[string][]HostRewrite{
		"相同地址":  {{Find: "a.example.com", Replace: "A.example.com", Formats: []string{"surge"}}},
		"带端口":   {{Find: "a.example.com:443", Replace: "b.example.com", Formats: []string{"surge"}}},
		"没选客户端": {{Find: "a.example.com", Replace: "b.example.com"}},
		"未知格式":  {{Find: "a.example.com", Replace: "b.example.com", Formats: []string{"nope"}}},
		"启用重复":  {ok, {Find: "A.example.com", Replace: "c.example.com", Formats: []string{"surge"}, Enabled: true}},
		"备注带换行": {{Find: "a.example.com", Replace: "b.example.com", Formats: []string{"surge"}, Note: "第一行\n第二行"}},
	}
	for name, in := range cases {
		if _, err := normalizeHostRewrites(in); err == nil {
			t.Errorf("%s 应被拒绝", name)
		}
	}
	// 停用的重复不算冲突
	dup := []HostRewrite{ok, {Find: "a.example.com", Replace: "c.example.com", Formats: []string{"surge"}, Enabled: false}}
	if _, err := normalizeHostRewrites(dup); err != nil {
		t.Errorf("停用的重复应允许: %v", err)
	}
}

// 替换映射最多 100 条：审计只记条数与摘要，满额时 data 也不超过审计 data 的 16KB 上限（audit service 的 maxDataBytes）。
func TestSetSubscriptionExtrasHostRewritesAuditFitsLimit(t *testing.T) {
	al := &auditLog{}
	s := newSubscriptionExtrasService(&kvStore{kv: map[string]json.RawMessage{}}, al)
	ctx := context.Background()
	// 地址取最长（253 字节），改前改后都是满 100 条：审计里两侧清单都要截断
	table := func(tag string) []HostRewrite {
		rules := make([]HostRewrite, MaxHostRewrites)
		for i := range rules {
			label := fmt.Sprintf("%s%03d", tag, i)
			long := label + "." + strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + "." + strings.Repeat("d", 50) + ".example"
			rules[i] = HostRewrite{
				Find:    "in-" + long[:len(long)-3],
				Replace: "out-" + long[:len(long)-4],
				Formats: HostRewriteFormats, Enabled: true, Note: strings.Repeat("备", maxHostRewriteNoteLen),
			}
		}
		return rules
	}
	first, second := table("x"), table("y")
	for _, rules := range [][]HostRewrite{first, second} {
		if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{HostRewrites: &rules}); err != nil {
			t.Fatalf("set: %v", err)
		}
	}
	if len(al.entries) != 2 {
		t.Fatalf("audit count %d", len(al.entries))
	}
	raw, _ := json.Marshal(al.entries[1].data)
	if len(raw) > 16<<10 {
		t.Fatalf("audit data %d bytes > 16KB", len(raw))
	}
	before := al.entries[1].data["before"].(map[string]any)
	after := al.entries[1].data["after"].(map[string]any)
	for _, side := range []struct {
		name  string
		m     map[string]any
		rules []HostRewrite
	}{{"before", before, first}, {"after", after, second}} {
		list := side.m[keySubscriptionHostRewrites+"_list"].([]string)
		cut, _ := side.m[keySubscriptionHostRewrites+"_list_truncated"].(int)
		if len(list) == 0 || cut == 0 || len(list)+cut != MaxHostRewrites {
			t.Fatalf("%s: listed %d, truncated %d", side.name, len(list), cut)
		}
		for i, l := range list {
			if want := side.rules[i].Find + "→" + side.rules[i].Replace; l != want {
				t.Fatalf("%s[%d] = %q, want %q", side.name, i, l, want)
			}
		}
		if side.m[keySubscriptionHostRewrites+"_count"] != MaxHostRewrites {
			t.Fatalf("%s count: %v", side.name, side.m)
		}
		if side.m[keySubscriptionHostRewrites+"_sha256"] != hostRewritesDigest(side.rules) {
			t.Fatalf("%s digest mismatch", side.name)
		}
	}
	if strings.Contains(string(raw), "备") {
		t.Fatalf("备注不进审计: %s", raw)
	}
}

// 条数少时清单完整、不记截断；停用的条目带「（停用）」，删到空时改后清单为空。
func TestSetSubscriptionExtrasHostRewritesAuditListsChanges(t *testing.T) {
	al := &auditLog{}
	s := newSubscriptionExtrasService(&kvStore{kv: map[string]json.RawMessage{}}, al)
	ctx := context.Background()
	rules := []HostRewrite{
		{Find: "entry.example.com", Replace: "cdn.example.net", Formats: []string{"clash"}, Enabled: true},
		{Find: "192.0.2.10", Replace: "198.51.100.20", Formats: []string{"singbox"}, Enabled: false},
	}
	empty := []HostRewrite{}
	for _, r := range [][]HostRewrite{rules, empty} {
		if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{HostRewrites: &r}); err != nil {
			t.Fatalf("set: %v", err)
		}
	}
	if len(al.entries) != 2 {
		t.Fatalf("audit count %d", len(al.entries))
	}
	added := al.entries[0].data["after"].(map[string]any)
	want := []string{"entry.example.com→cdn.example.net", "192.0.2.10→198.51.100.20（停用）"}
	if got := added[keySubscriptionHostRewrites+"_list"].([]string); !slices.Equal(got, want) {
		t.Fatalf("list %q, want %q", got, want)
	}
	if _, ok := added[keySubscriptionHostRewrites+"_list_truncated"]; ok {
		t.Fatalf("不该记截断: %v", added)
	}
	removed := al.entries[1].data
	if got := removed["before"].(map[string]any)[keySubscriptionHostRewrites+"_list"].([]string); !slices.Equal(got, want) {
		t.Fatalf("before list %q", got)
	}
	if got := removed["after"].(map[string]any)[keySubscriptionHostRewrites+"_list"].([]string); len(got) != 0 {
		t.Fatalf("after list %q", got)
	}
}

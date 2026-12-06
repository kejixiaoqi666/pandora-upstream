package service

// 按域名豁免（defense_exempt_host.go）的纯函数测试与 PostgreSQL 集成测试。

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

func TestNormalizeExemptionHost(t *testing.T) {
	ok := map[string]string{
		"Entry.Example.COM.": "entry.example.com",
		" a-b.example.net ":  "a-b.example.net",
		"x1.example.io":      "x1.example.io",
	}
	for in, want := range ok {
		if got, msg := normalizeExemptionHost(in); got != want || msg != "" {
			t.Fatalf("%q → %q %q，想要 %q", in, got, msg, want)
		}
	}
	for _, bad := range []string{"", "localhost", "-a.example.com", "a-.example.com", "a..example.com", "a_b.example.com", "1.2.3.4", "例子.com"} {
		if got, msg := normalizeExemptionHost(bad); got != "" || msg == "" {
			t.Fatalf("%q 应被拒：%q", bad, got)
		}
	}
}

func TestLooksLikeExemptionHost(t *testing.T) {
	for in, want := range map[string]bool{
		"entry.example.com": true, "203.0.113.7": false, "203.0.113.0/24": false, "2001:db8::1": false, "2001:db8::/48": false, "": false,
	} {
		if LooksLikeExemptionHost(in) != want {
			t.Fatalf("%q 判断错", in)
		}
	}
}

func TestUsableExemptionAddrs(t *testing.T) {
	in := []netip.Addr{
		netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("::ffff:198.51.100.2"),
		netip.MustParseAddr("10.1.2.3"), netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("198.18.1.159"), netip.MustParseAddr("2001:db8::5"),
	}
	got := usableExemptionAddrs(in)
	want := []string{"198.51.100.2", "203.0.113.9", "2001:db8::5"}
	if len(got) != len(want) {
		t.Fatalf("得 %v", got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("得 %v，想要 %v", got, want)
		}
	}
}

func TestExemptionSetMatchesHosts(t *testing.T) {
	set := exemptionSet{hosts: []hostExemption{{host: "entry.example.com", prefix: sourcePrefix(netip.MustParseAddr("203.0.113.9"))}}}
	src, why, hit := set.match(netip.MustParsePrefix("203.0.113.9/32"))
	if !hit || src != ExemptManual || why != "域名 entry.example.com（203.0.113.9）" {
		t.Fatalf("应命中域名豁免：%v %q %v", src, why, hit)
	}
	if _, _, hit := set.match(netip.MustParsePrefix("203.0.113.10/32")); hit {
		t.Fatal("别的地址不应命中")
	}
	if ps := set.prefixes(); len(ps) != 1 || ps[0].String() != "203.0.113.9/32" {
		t.Fatalf("下发给节点的豁免前缀应含域名地址：%v", ps)
	}
}

// 登记域名 → 立刻解析落库 → 参与规则编译的剔除；换 IP 后旧地址放回、新地址剔除；解析失败保留旧地址；删除走同一个接口。
func TestExemptionHostLifecyclePG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	addrs := map[string][]netip.Addr{"entry.example.com": {netip.MustParseAddr("203.0.113.9")}}
	var lookupErr error
	orig := lookupExemptionHost
	lookupExemptionHost = func(_ context.Context, host string) ([]netip.Addr, error) { return addrs[host], lookupErr }
	t.Cleanup(func() { lookupExemptionHost = orig })

	got, err := svc.CreateExemptionHost(ctx, DefenseExemptionInput{Prefix: "Entry.Example.com.", Note: "自家入口"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Hostname != "entry.example.com" || len(got.Addrs) != 1 || got.ResolvedAt == nil {
		t.Fatalf("登记后应已解析：%+v", got)
	}
	var n int64
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`, ActionDefenseExemptionCreate, got.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("应写 1 条审计：%d %v", n, err)
	}
	if _, err := svc.CreateExemptionHost(ctx, DefenseExemptionInput{Prefix: "entry.example.com"}); exFields(t, err)["prefix"] == "" {
		t.Fatal("重复域名应 422")
	}

	drop := func(ip string) bool {
		_, dropped, err := svc.FilterDenyPrefixes(ctx, []netip.Prefix{netip.MustParsePrefix(ip + "/32")})
		if err != nil {
			t.Fatal(err)
		}
		return len(dropped) == 1
	}
	if !drop("203.0.113.9") {
		t.Fatal("域名解析出的地址应被剔出封禁")
	}

	// 换 IP
	addrs["entry.example.com"] = []netip.Addr{netip.MustParseAddr("198.51.100.20")}
	res, err := svc.ResolveExemptionHosts(ctx)
	if err != nil || res.Hosts != 1 || res.Changed != 1 || res.Failed != 0 {
		t.Fatalf("换 IP 应记 1 次变化：%+v %v", res, err)
	}
	if drop("203.0.113.9") || !drop("198.51.100.20") {
		t.Fatal("换 IP 后旧地址应放回、新地址应剔除")
	}

	// 解析失败：保留上一次的地址，记原因
	lookupErr = errors.New("no such host")
	if res, err = svc.ResolveExemptionHosts(ctx); err != nil || res.Failed != 1 {
		t.Fatalf("解析失败应计 1：%+v %v", res, err)
	}
	if !drop("198.51.100.20") {
		t.Fatal("解析失败时应保留上一次的地址")
	}
	ov, err := svc.ExemptionOverview(ctx)
	if err != nil || len(ov.Hosts) != 1 || ov.Hosts[0].ResolveError == "" || len(ov.Hosts[0].Addrs) != 1 {
		t.Fatalf("总览应带域名、旧地址与失败原因：%+v %v", ov.Hosts, err)
	}

	// 删除走 DeleteExemption（按 id 落到域名表），写审计
	if err := svc.DeleteExemption(ctx, got.ID, "不用了"); err != nil {
		t.Fatal(err)
	}
	if drop("198.51.100.20") {
		t.Fatal("删除后不应再豁免")
	}
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`, ActionDefenseExemptionDelete, got.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("删除应写 1 条审计：%d %v", n, err)
	}
}

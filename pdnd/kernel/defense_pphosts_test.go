package kernel

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
)

func stubLookup(t *testing.T, table map[string][]string, fail map[string]bool) {
	t.Helper()
	orig := lookupNetIP
	lookupNetIP = func(_ context.Context, host string) ([]netip.Addr, error) {
		if fail[host] {
			return nil, errors.New("lookup failed")
		}
		var out []netip.Addr
		for _, s := range table[host] {
			out = append(out, netip.MustParseAddr(s))
		}
		return out, nil
	}
	t.Cleanup(func() {
		lookupNetIP = orig
		resolveProxyProtocolHosts(context.Background(), nil)
	})
}

func TestParseTrustListAcceptsHostnames(t *testing.T) {
	c, err := ParseDefenseConfig([]byte(`{"proxy_protocol":{"from":["203.0.113.7","198.51.100.0/24","Entry-1.Example.com."]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ProxyProtocolFrom) != 2 {
		t.Fatalf("prefixes = %v", c.ProxyProtocolFrom)
	}
	if !slices.Equal(c.ProxyProtocolHosts, []string{"entry-1.example.com"}) {
		t.Fatalf("hosts = %v", c.ProxyProtocolHosts)
	}
}

func TestParseTrustListRejectsWildcardAndJunk(t *testing.T) {
	for _, bad := range []string{"*.example.com", "localhost", "exa mple.com", "-bad.example.com", "a..b"} {
		if _, err := ParseDefenseConfig([]byte(`{"proxy_protocol":{"from":["` + bad + `"]}}`)); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestResolvedHostsAreTrustedAndInfrastructure(t *testing.T) {
	stubLookup(t, map[string][]string{"entry.example.com": {"203.0.113.9", "2001:db8::9"}}, nil)
	cfg := DefaultDefenseConfig()
	cfg.ProxyProtocolHosts = []string{"entry.example.com"}
	if failed := resolveProxyProtocolHosts(context.Background(), cfg.ProxyProtocolHosts); len(failed) != 0 {
		t.Fatalf("failed = %v", failed)
	}
	for _, s := range []string{"203.0.113.9", "2001:db8::9", "::ffff:203.0.113.9"} {
		if _, ok := cfg.infrastructurePrefix(netip.MustParseAddr(s)); !ok {
			t.Errorf("%s should be trusted", s)
		}
	}
	if _, ok := cfg.infrastructurePrefix(netip.MustParseAddr("203.0.113.10")); ok {
		t.Error("neighbour address must not be trusted")
	}
}

func TestResolveFailureKeepsLastAndRemovalClears(t *testing.T) {
	table := map[string][]string{"entry.example.com": {"203.0.113.9"}}
	fail := map[string]bool{}
	stubLookup(t, table, fail)
	ctx := context.Background()
	resolveProxyProtocolHosts(ctx, []string{"entry.example.com"})

	fail["entry.example.com"] = true // DNS 抖动：沿用上次
	if failed := resolveProxyProtocolHosts(ctx, []string{"entry.example.com"}); len(failed) != 1 {
		t.Fatalf("failed = %v", failed)
	}
	if got := resolvedProxyProtocolHosts(); len(got) != 1 || got[0].Addr() != netip.MustParseAddr("203.0.113.9") {
		t.Fatalf("kept = %v", got)
	}

	fail["entry.example.com"] = false // 前置换了 IP：旧地址不再可信
	table["entry.example.com"] = []string{"203.0.113.20"}
	resolveProxyProtocolHosts(ctx, []string{"entry.example.com"})
	if got := resolvedProxyProtocolHosts(); len(got) != 1 || got[0].Addr() != netip.MustParseAddr("203.0.113.20") {
		t.Fatalf("after change = %v", got)
	}

	resolveProxyProtocolHosts(ctx, nil) // 从配置删掉
	if got := resolvedProxyProtocolHosts(); len(got) != 0 {
		t.Fatalf("after removal = %v", got)
	}
}

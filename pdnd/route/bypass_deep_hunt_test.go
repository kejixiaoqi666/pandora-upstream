package route

import (
	"net/netip"
	"testing"
)

func TestRouteBlockBypassMatrixDeepHunt(t *testing.T) {
	outbounds := map[string]bool{"direct": true, "block": true}

	t.Run("IPLiteralInDomainMatchesWithoutResolver", func(t *testing.T) {
		e, err := CompileStrict([]RawRule{
			{Matcher: map[string]any{"ip_cidr": []any{"127.0.0.0/8", "169.254.0.0/16", "::1/128"}}, OutboundTag: "block"},
		}, outbounds, "direct", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, dom := range []string{"127.0.0.1", "169.254.169.254", "::ffff:127.0.0.1", "[::ffff:127.0.0.1]", "[::1]", "::1%lo", "[::1%lo]"} {
			if got := e.Match(Meta{Domain: dom, Network: "tcp", Port: 80}); got != "block" {
				t.Errorf("Match(Domain=%q, ResolveIP=nil) = %q, want block", dom, got)
			}
		}
	})

	t.Run("DoubleTrailingDotAndCaseCannotBypassDomainBlock", func(t *testing.T) {
		e, err := CompileStrict([]RawRule{
			{Matcher: map[string]any{"domain": "blocked.example.com."}, OutboundTag: "block"},
			{Matcher: map[string]any{"domain_suffix": "forbidden.test."}, OutboundTag: "block"},
		}, outbounds, "direct", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, dom := range []string{
			"BLOCKED.EXAMPLE.COM",
			"blocked.example.com.",
			"blocked.example.com..",
			"BLOCKED.EXAMPLE.COM...",
			"sub.FORBIDDEN.TEST.",
			"sub.forbidden.test..",
		} {
			if got := e.Match(Meta{Domain: dom, Network: "tcp", Port: 443}); got != "block" {
				t.Errorf("Match(Domain=%q) = %q, want block", dom, got)
			}
		}
	})

	t.Run("ZonedResolvedIPAndZonedSourceIPMatchCIDR", func(t *testing.T) {
		e, err := CompileStrict([]RawRule{
			{Matcher: map[string]any{"ip_cidr": []any{"::1/128", "fe80::/10"}}, OutboundTag: "block"},
			{Matcher: map[string]any{"source_ip_cidr": []any{"fe80::/10", "::1/128"}}, OutboundTag: "block"},
		}, outbounds, "direct", nil)
		if err != nil {
			t.Fatal(err)
		}
		resolveZoned := func(host string) []netip.Addr {
			if host == "zoned-ll.test" {
				return []netip.Addr{netip.MustParseAddr("fe80::1%eth0")}
			}
			return []netip.Addr{netip.MustParseAddr("::1%lo")}
		}
		for _, host := range []string{"zoned-ll.test", "zoned-lo.test"} {
			if got := e.Match(Meta{Domain: host, ResolveIP: resolveZoned, Network: "tcp", Port: 80}); got != "block" {
				t.Errorf("Match(Domain=%q -> zoned IP) = %q, want block", host, got)
			}
		}
		if got := e.Match(Meta{
			IP:       netip.MustParseAddr("1.1.1.1"),
			SourceIP: netip.MustParseAddr("fe80::1%eth0"),
			Network:  "tcp",
			Port:     80,
		}); got != "block" {
			t.Errorf("Match(SourceIP=fe80::1%%eth0) = %q, want block", got)
		}
	})
}

package service

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestHostResolverRefreshesEverySecond(t *testing.T) {
	calls := 0
	cur := netip.MustParseAddr("203.0.113.1")
	r := &hostResolver{lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
		calls++
		if host != "entry.example.test" {
			t.Fatalf("host = %q", host)
		}
		return []netip.Addr{cur}, nil
	}}
	t0 := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	if got := r.resolve(ctx, "entry.example.test", t0); len(got) != 1 || got[0] != cur {
		t.Fatalf("首次解析 = %v", got)
	}
	cur = netip.MustParseAddr("203.0.113.2")
	if got := r.resolve(ctx, "entry.example.test", t0.Add(500*time.Millisecond)); got[0] != netip.MustParseAddr("203.0.113.1") || calls != 1 {
		t.Fatalf("1 秒内应复用缓存: %v calls=%d", got, calls)
	}
	if got := r.resolve(ctx, "entry.example.test", t0.Add(1100*time.Millisecond)); got[0] != cur || calls != 2 {
		t.Fatalf("过 1 秒应换新地址: %v calls=%d", got, calls)
	}
}

func TestHostResolverKeepsLastGoodOnFailure(t *testing.T) {
	fail := false
	r := &hostResolver{lookup: func(context.Context, string) ([]netip.Addr, error) {
		if fail {
			return nil, errors.New("dns down")
		}
		return []netip.Addr{netip.MustParseAddr("203.0.113.1")}, nil
	}}
	t0 := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	r.resolve(ctx, "entry.example.test", t0)
	fail = true
	got := r.resolve(ctx, "entry.example.test", t0.Add(2*time.Second))
	if len(got) != 1 || got[0] != netip.MustParseAddr("203.0.113.1") {
		t.Fatalf("解析失败应沿用上次结果: %v", got)
	}
}

func TestHostResolverMapsV4InV6(t *testing.T) {
	r := &hostResolver{lookup: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("::ffff:203.0.113.9")}, nil
	}}
	got := r.resolve(context.Background(), "entry.example.test", time.Now())
	if len(got) != 1 || !got[0].Is4() {
		t.Fatalf("应还原成 IPv4: %v", got)
	}
}

func TestCoverAnswersExpandsDomainEntries(t *testing.T) {
	s := &Service{now: func() time.Time { return time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC) }}
	s.hosts.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.51.100.7")}, nil
	}
	covers := map[string]string{
		"203.0.113.10":       "ip.example.org",
		"entry.example.test": "ddns.example.org",
		"other.example.test": "other.example.org",
	}
	byName, short := s.coverAnswers(context.Background(), covers, map[string]struct{}{"ip.example.org": {}, "ddns.example.org": {}})
	if len(byName) != 2 || byName["ddns.example.org"][0] != netip.MustParseAddr("198.51.100.7") || byName["ip.example.org"][0] != netip.MustParseAddr("203.0.113.10") {
		t.Fatalf("byName = %v", byName)
	}
	if !short["ddns.example.org"] || short["ip.example.org"] {
		t.Fatalf("short = %v", short)
	}

	out, err := answerCover(dnsQuery(t, "ddns.example.org.", dnsmessage.TypeA), byName, dohTTLFor(short))
	if err != nil {
		t.Fatal(err)
	}
	_, ans := parseReply(t, out)
	if len(ans) != 1 || ans[0].Header.TTL != dohTTLDomain {
		t.Fatalf("域名条目应用短 TTL: %+v", ans)
	}
	out, err = answerCover(dnsQuery(t, "ip.example.org.", dnsmessage.TypeA), byName, dohTTLFor(short))
	if err != nil {
		t.Fatal(err)
	}
	if _, ans = parseReply(t, out); len(ans) != 1 || ans[0].Header.TTL != dohTTL {
		t.Fatalf("IP 条目仍用 dohTTL: %+v", ans)
	}
}

func TestCoverAnswersDomainUnresolvedStillKnown(t *testing.T) {
	s := &Service{now: time.Now}
	s.hosts.lookup = func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("down") }
	byName, _ := s.coverAnswers(context.Background(), map[string]string{"entry.example.test": "ddns.example.org"}, nil)
	if _, ok := byName["ddns.example.org"]; !ok {
		t.Fatal("域名暂时解析不出时名字仍应存在（答空 NOERROR，不答 NXDOMAIN 让客户端缓存否定结果）")
	}
}

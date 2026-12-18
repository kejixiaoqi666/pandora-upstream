package service

import (
	"context"
	"net/netip"
	"testing"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// 按网段拉黑（比如整段云厂商 ASN）不误封自家机器：自家地址只认精确写到它的拦截；
// 同网段里的外人照拦，单独写了自家地址的拦截照样生效。
func TestIPDenyRangeSkipsOwnAddrs(t *testing.T) {
	ctx := context.Background()
	s := New(nil, nil, nil)
	snap := buildSnapshot(model.Settings{Mode: ModeEnforce}, []model.Rule{
		{Kind: KindIP, Action: ActionDeny, Scope: ScopeAll, Value: "198.51.100.0/24"},
		{Kind: KindIP, Action: ActionDeny, Scope: ScopeAll, Value: "198.51.100.9"},
	})
	snap.ownIPs.add("198.51.100.7/32")
	snap.ownIPs.add("198.51.100.9/32")
	snap.ownIPs.seal()
	s.snap.Store(snap)

	if got := s.Check(ctx, ScopeSubscription, "198.51.100.7", "clash.meta/1.18", "tok-own-aaaaaaaa"); got != DecisionPass {
		t.Fatalf("自家机器落在拉黑网段里不应被拦：got=%s", got)
	}
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "Mozilla/5.0", ""); got != DecisionPass {
		t.Fatalf("网站范围同样不应误拦自家机器：got=%s", got)
	}
	if got := s.Check(ctx, ScopeSubscription, "198.51.100.8", "clash.meta/1.18", "tok-out-bbbbbbbb"); got != DecisionBlock {
		t.Fatalf("同网段的外人照拦：got=%s", got)
	}
	if got := s.Check(ctx, ScopeSubscription, "198.51.100.9", "clash.meta/1.18", "tok-own-cccccccc"); got != DecisionBlock {
		t.Fatalf("精确写到自家地址的拦截照样生效：got=%s", got)
	}
	sr := snap.scopes[ScopeSubscription]
	if snap.ipDenied(sr, netip.MustParseAddr("198.51.100.7")) || !snap.ipDenied(sr, netip.MustParseAddr("198.51.100.8")) {
		t.Fatal("ipDenied 口径不对")
	}
}

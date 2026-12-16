package service

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type shopSubs struct{ *fakeSubs }

const fallbackShopURL = "https://sub.example.test/redeem"

func (shopSubs) ResellerRedeemURL(context.Context) (string, error) { return fallbackShopURL, nil }

func TestShopLifecycle(t *testing.T) {
	e := newEnv(t)
	s := e.svc
	admin, owner, second := e.newUser(), e.newUser(), e.newUser()
	ctx := asUser(e.ctx, owner)
	for _, id := range []uuid.UUID{owner, second} {
		if err := s.repo.UpsertReseller(ctx, id, admin, time.Now(), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	s.subs = shopSubs{e.subs}
	platform := []string{fallbackShopURL}
	s.platformHosts = func(context.Context) ([]string, error) { return platform, nil }
	dns := false
	var expiry time.Time
	s.probeShop = func(context.Context, ShopDomain) (bool, time.Time) { return dns, expiry }
	check := func(want string, v ShopDomain, err error) {
		t.Helper()
		url := fallbackShopURL
		var id uuid.UUID
		if want == "active" {
			url = "https://shop.example.test/redeem"
			id = owner
		}
		if err != nil || v.Status != want || v.RedeemURL != url {
			t.Fatalf("want %s got %+v %v", want, v, err)
		}
		if got, err := s.ShopHost(ctx, "shop.example.test"); err != nil || got.Owner != id {
			t.Fatalf("ShopHost %v %v", got, err)
		}
	}
	v, err := s.ShopDomain(ctx)
	check("none", v, err)
	v, err = s.PrepareShop(ctx, " 兑换.Example.Test ")
	check("pending", v, err)
	if v.Host != "xn--e5q535b.example.test" || v.TXTName != "_pandora."+v.Host {
		t.Fatal(v.Host, v.TXTName)
	}
	v, err = s.DeleteShop(ctx)
	check("none", v, err)
	for _, bad := range []string{"兑换.sub.example.test", "兑换.test/path", "兑换..test", strings.Repeat("兑", 60) + ".test"} {
		if _, err := s.PrepareShop(ctx, bad); err == nil {
			t.Fatal(bad)
		}
	}
	for _, bad := range []string{"sub.example.test", "a.sub.example.test", "example.test", "127.0.0.1", "*.example.test", "host.test:443", "abc.test/", strings.Repeat("a", 64) + ".test"} {
		if _, err := s.PrepareShop(ctx, bad); err == nil {
			t.Fatal(bad)
		}
	}
	v, err = s.PrepareShop(ctx, "Shop.Example.Test")
	check("pending", v, err)
	if v.TXTName != "_pandora.shop.example.test" || v.Target != "sub.example.test" || v.TXTValue == "" {
		t.Fatal(v)
	}
	first := v.TXTValue
	other, err := s.PrepareShop(asUser(e.ctx, second), v.Host)
	if err != nil || other.TXTValue == first {
		t.Fatal(other, err)
	}
	v, err = s.VerifyShop(ctx)
	check("failed", v, err)
	dns = true
	v, err = s.VerifyShop(ctx)
	check("issuing", v, err)
	expiry = time.Now().Add(time.Hour)
	if err := s.RefreshShops(ctx); err != nil {
		t.Fatal(err)
	}
	v, err = s.ShopDomain(ctx)
	check("active", v, err)
	platform = append(platform, v.Host)
	v, err = s.ShopDomain(ctx)
	check("failed", v, err)
	platform = platform[:1]
	dns = false
	if err := s.RefreshShops(ctx); err != nil {
		t.Fatal(err)
	}
	v, err = s.ShopDomain(ctx)
	check("failed", v, err)
	old, err := s.repo.Shop(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	v, err = s.DeleteShop(ctx)
	check("none", v, err)
	v, err = s.PrepareShop(ctx, old.Host)
	check("pending", v, err)
	if v.TXTValue == first {
		t.Fatal("重新绑定复用了旧 TXT")
	}
	if updated, err := s.repo.CheckedShop(ctx, old, "active", &expiry); updated || err != nil {
		t.Fatal(updated, err)
	}
}

func TestShopDNSAddresses(t *testing.T) {
	target := []netip.Addr{netip.MustParseAddr("1.1.1.1")}
	if !pointsTo(target, target) || pointsTo(nil, target) {
		t.Fatal("目标地址校验错误")
	}
	for _, extra := range []string{"8.8.8.8", "::1", "10.1.2.3"} {
		if pointsTo(append(target, netip.MustParseAddr(extra)), target) {
			t.Fatal(extra)
		}
	}
}

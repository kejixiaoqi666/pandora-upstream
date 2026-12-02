package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// 分销订阅的链接只出在分销专用组：没有分销组时回空串，绝不回落到面板地址；零售订阅永远选不到分销组。
func TestSubscribeURLForReseller(t *testing.T) {
	fallback := "https://panel.example.test"
	prefix := "a1b2c3d4e5f6"
	token := "tok"
	retail := DomainGroup{ID: uuid.New(), Name: "默认", IsDefault: true,
		Domains: []Domain{{BaseURL: "https://sub.example.test", Weight: 1}}}
	resellerGroup := DomainGroup{ID: uuid.New(), Name: "分销", IsReseller: true,
		Domains: []Domain{{BaseURL: "https://r1.example.test", Weight: 1}, {BaseURL: "https://r2.example.test", Weight: 9}}}

	both := &extrasSnapshot{domains: newDomainSet([]DomainGroup{resellerGroup, retail})}
	if got, want := subscribeURLFor(both, true, nil, fallback, prefix, token), linkURL("https://r2.example.test", prefix, token); got != want {
		t.Fatalf("分销订阅: got %q want %q", got, want)
	}
	if got, want := subscribeURLFor(both, false, nil, fallback, prefix, token), linkURL("https://sub.example.test", prefix, token); got != want {
		t.Fatalf("零售订阅不该选到分销组: got %q want %q", got, want)
	}

	onlyReseller := &extrasSnapshot{domains: newDomainSet([]DomainGroup{resellerGroup})}
	if got, want := subscribeURLFor(onlyReseller, false, nil, fallback, prefix, token), linkURL(fallback, prefix, token); got != want {
		t.Fatalf("只有分销组时零售订阅回落面板地址: got %q want %q", got, want)
	}

	onlyRetail := &extrasSnapshot{domains: newDomainSet([]DomainGroup{retail})}
	for name, ex := range map[string]*extrasSnapshot{"没有分销组": onlyRetail, "没有快照": nil} {
		if got := subscribeURLFor(ex, true, nil, fallback, prefix, token); got != "" {
			t.Fatalf("%s: 分销订阅应回空串，got %q", name, got)
		}
	}
	if g := onlyRetail.domains.groupForSub(true, nil); g != nil {
		t.Fatalf("没有分销组时分销订阅不该分到组：%+v", g)
	}
}

func TestResellerProfileName(t *testing.T) {
	cases := []struct{ brand, plan, want string }{
		{"星河加速", "月付 200G", "星河加速"},
		{"  ", "月付 200G", "月付 200G"},
		{"", "", resellerFallbackName},
	}
	for _, c := range cases {
		if got := resellerProfileName(c.brand, c.plan); got != c.want {
			t.Fatalf("resellerProfileName(%q,%q) = %q want %q", c.brand, c.plan, got, c.want)
		}
	}
}

func TestCountsAsFirstUse(t *testing.T) {
	cases := []struct {
		ua, family string
		want       bool
	}{
		{"clash-verge/v2.5.8", "clash", true},
		{"Shadowrocket/2070 CFNetwork/1410.0.3", "shadowrocket", true},
		{"curl/8.5.0", "other", true},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/130.0", "other", false},
		{"TelegramBot (like TwitterBot)", "other", false},
		{"Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)", "other", false},
		{"WhatsApp/2.23.20.0", "other", false},
		{"facebookexternalhit/1.1", "other", false},
	}
	for _, c := range cases {
		if got := countsAsFirstUse(c.ua, c.family); got != c.want {
			t.Fatalf("countsAsFirstUse(%q,%q) = %v want %v", c.ua, c.family, got, c.want)
		}
	}
}

// 待激活的分销订阅不管占位期末过没过都算生效；续费窗口关了照样停用。
func TestStateAtPending(t *testing.T) {
	now := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	past := now.Add(-48 * time.Hour)
	if st := StateAt(StatusActive, past, nil, true, now); st != StateLive {
		t.Fatalf("待激活占位期末已过：got %s want live", st)
	}
	if st := StateAt(StatusActive, past, nil, false, now); st != StateRevivable {
		t.Fatalf("非待激活期末已过：got %s want revivable", st)
	}
	if st := StateAt(StatusActive, past, &past, true, now); st != StateEnded {
		t.Fatalf("窗口已关：got %s want ended", st)
	}
}

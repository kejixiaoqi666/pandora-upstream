package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

type fakePaid map[uuid.UUID]bool

func (f fakePaid) PaidUsers(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		if f[id] {
			out[id] = true
		}
	}
	return out, nil
}

var (
	clsUS = ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, Country: "US", ASN: 16509}
	clsCN = ipintel.Class{Kind: ipintel.KindISP, Confidence: ipintel.ConfHigh, Country: "CN", Domestic: true, ASN: 4134}
)

func srcOf(country string, domestic, registered bool, last time.Time) repo.LoginSource {
	return repo.LoginSource{Country: country, Domestic: domestic, Registered: registered, Hits: 1, FirstAt: last, LastAt: last}
}

func TestEvalForeignPaidIdle(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	foreign := []repo.LoginSource{srcOf("US", false, true, now)}
	old := AccountFact{Created: now.Add(-72 * time.Hour)}
	if _, ok := evalForeignPaidIdle(foreign, true, old, true, 0, now); !ok {
		t.Fatal("境外注册、已付款、满 48 小时、没用过，应命中")
	}
	cases := map[string]func() bool{
		"没付款": func() bool { _, ok := evalForeignPaidIdle(foreign, false, old, true, 0, now); return ok },
		"不满 48 小时": func() bool {
			_, ok := evalForeignPaidIdle(foreign, true, AccountFact{Created: now.Add(-10 * time.Hour)}, true, 0, now)
			return ok
		},
		"拉取成功过": func() bool { _, ok := evalForeignPaidIdle(foreign, true, old, true, 2, now); return ok },
		"用过流量": func() bool {
			_, ok := evalForeignPaidIdle(foreign, true, AccountFact{Created: old.Created, UsedBytes: 1}, true, 0, now)
			return ok
		},
		"大陆注册": func() bool {
			_, ok := evalForeignPaidIdle([]repo.LoginSource{srcOf("CN", true, true, now)}, true, old, true, 0, now)
			return ok
		},
		"只是境外登录不是注册": func() bool {
			_, ok := evalForeignPaidIdle([]repo.LoginSource{srcOf("US", false, false, now)}, true, old, true, 0, now)
			return ok
		},
		"没有订阅事实": func() bool { _, ok := evalForeignPaidIdle(foreign, true, AccountFact{}, false, 0, now); return ok },
	}
	for name, f := range cases {
		if f() {
			t.Errorf("%s：不该命中", name)
		}
	}
}

func TestEvalEntryMismatch(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	since := now.Add(-behaviorWindow)
	us := func(n int) []obs {
		var o []obs
		for i := 0; i < n; i++ {
			o = append(o, obs{ok: true, class: clsUS})
		}
		return o
	}
	cnLogin := []repo.LoginSource{srcOf("CN", true, false, now)}
	if h, ok := evalEntryMismatch(cnLogin, us(3), since); !ok || h.Code != RuleEntryMismatch {
		t.Fatalf("登录在大陆、拉取全在美国应命中：%+v", h)
	}
	if _, ok := evalEntryMismatch(cnLogin, us(2), since); ok {
		t.Fatal("拉取不足 3 次不该命中")
	}
	if _, ok := evalEntryMismatch([]repo.LoginSource{srcOf("US", false, false, now)}, us(3), since); ok {
		t.Fatal("国家有交集不该命中")
	}
	if _, ok := evalEntryMismatch([]repo.LoginSource{srcOf("CN", true, false, now.Add(-30*24*time.Hour))}, us(3), since); ok {
		t.Fatal("登录来源在窗口外不该算")
	}
	failed := []obs{{ok: false, class: clsUS}, {ok: false, class: clsUS}, {ok: false, class: clsUS}}
	if _, ok := evalEntryMismatch(cnLogin, failed, since); ok {
		t.Fatal("失败的拉取不算")
	}
}

func TestLoginSourcesFlushCapAndRules(t *testing.T) {
	e := newPGEnv(t)
	e.svc.UseIPClass(byAddr{"192.0.2.10": clsUS, "203.0.113.5": clsCN})
	a := e.user("foreign-paid@example.test")
	at := func(ip string) context.Context { return reqmeta.With(e.ctx, reqmeta.Meta{IP: ip}) }

	e.svc.NoteAccountSource(at("192.0.2.10"), a, true)
	e.svc.NoteAccountSource(at("192.0.2.10"), a, false)
	e.svc.NoteAccountSource(at("not-an-ip"), a, false)
	e.svc.flushLoginSources(e.ctx)
	got := e.svc.loginSourcesOf(e.ctx, a)
	if len(got) != 1 || got[0].Country != "US" || !got[0].Registered || got[0].Hits != 2 || got[0].ASN != 16509 {
		t.Fatalf("来源：%+v", got)
	}

	// 每个账号最多留 loginMaxPerUser 个来源，新来源超出就丢
	b := e.user("many-sources@example.test")
	classes := byAddr{}
	for i := 0; i < loginMaxPerUser+3; i++ {
		classes[fmt.Sprintf("198.51.100.%d", i+1)] = ipintel.Class{Kind: ipintel.KindISP, Country: "CN", Domestic: true, ASN: uint32(64600 + i)}
	}
	e.svc.UseIPClass(classes)
	for i := 0; i < loginMaxPerUser+3; i++ {
		e.svc.NoteAccountSource(at(fmt.Sprintf("198.51.100.%d", i+1)), b, false)
	}
	e.svc.flushLoginSources(e.ctx)
	if n := len(e.svc.loginSourcesOf(e.ctx, b)); n != loginMaxPerUser {
		t.Fatalf("每账号最多 %d 个来源，实际 %d", loginMaxPerUser, n)
	}

	// 规则：账号 a 境外注册 + 已付款 + 开通满 48 小时 + 没拉过
	now := e.svc.clock()
	e.svc.UsePaid(fakePaid{a: true})
	factOf := map[uuid.UUID]AccountFact{a: {UserID: a, Created: now.Add(-72 * time.Hour)}}
	hits, err := e.svc.entryHits(e.ctx, now, factOf, map[uuid.UUID]*acctInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits[a]) != 1 || hits[a][0].Code != RuleForeignPaidIdle {
		t.Fatalf("应命中境外注册付款后无使用：%+v", hits)
	}
	if len(hits[b]) != 0 {
		t.Fatalf("没有境外注册、没付款的不该命中：%+v", hits[b])
	}
	// 没装配付费来源时这条不跑
	e.svc.UsePaid(nil)
	if hits, err = e.svc.entryHits(e.ctx, now, factOf, map[uuid.UUID]*acctInput{}); err != nil || len(hits[a]) != 0 {
		t.Fatalf("没有付费来源不该命中：%+v %v", hits, err)
	}
}

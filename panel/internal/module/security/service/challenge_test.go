package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

// siteOnlyLimiter 只对网站入口的按 IP 限流判超限，别的规则放行（挑战接口自己的限流在 handler，不经这里）。
type siteOnlyLimiter struct{}

func (siteOnlyLimiter) Allow(_ context.Context, r ratelimit.Rule, _ string) error {
	if r.Name == "guard_site_ip" {
		return errors.New("limited")
	}
	return nil
}

type fakeChallenger struct {
	ok       bool
	verifyOK bool
	verified int
}

func (f *fakeChallenger) ChallengeConfig(context.Context) (string, string, bool, error) {
	return "turnstile", "site-key", f.ok, nil
}

func (f *fakeChallenger) VerifyChallenge(context.Context, string) error {
	f.verified++
	if !f.verifyOK {
		return errors.New("bad token")
	}
	return nil
}

func challengeService(t *testing.T, challenge bool, ch *fakeChallenger, rules ...model.Rule) (*Service, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	s := New(nil, nil, siteOnlyLimiter{})
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, SiteIPPerMinute: 1, SiteChallenge: challenge}, rules))
	s.UseRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	if ch != nil {
		s.UseChallenger(ch)
	}
	return s, mr
}

func TestSiteHitChallengesThenPassesAfterSolved(t *testing.T) {
	ctx := context.Background()
	ch := &fakeChallenger{ok: true, verifyOK: true}
	s, _ := challengeService(t, true, ch)

	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "Mozilla/5.0", ""); got != DecisionChallenge {
		t.Fatalf("超限的网站请求应要求验证，得到 %q", got)
	}
	if err := s.SolveChallenge(ctx, "198.51.100.7", "tok"); err != nil {
		t.Fatalf("SolveChallenge: %v", err)
	}
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "Mozilla/5.0", ""); got != DecisionPass {
		t.Fatalf("验证通过后该来源应放行，得到 %q", got)
	}
	// 别的来源不受影响
	if got := s.Check(ctx, ScopeSite, "198.51.100.8", "Mozilla/5.0", ""); got != DecisionChallenge {
		t.Fatalf("别的来源仍应要求验证，得到 %q", got)
	}
}

func TestChallengeFallsBackToBlockWhenNotAvailable(t *testing.T) {
	ctx := context.Background()
	// 人机验证没配好：直接拦
	s, _ := challengeService(t, true, &fakeChallenger{ok: false})
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "x", ""); got != DecisionBlock {
		t.Fatalf("没配好人机验证应直接拦，得到 %q", got)
	}
	// 没开挑战：直接拦
	s, _ = challengeService(t, false, &fakeChallenger{ok: true})
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "x", ""); got != DecisionBlock {
		t.Fatalf("没开挑战应直接拦，得到 %q", got)
	}
}

func TestChallengeDoesNotOverrideDenyList(t *testing.T) {
	ctx := context.Background()
	s, _ := challengeService(t, true, &fakeChallenger{ok: true, verifyOK: true}, rule(KindIP, ActionDeny, ScopeAll, "198.51.100.7"))
	if err := s.SolveChallenge(ctx, "198.51.100.7", "tok"); err != nil {
		t.Fatal(err)
	}
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "x", ""); got != DecisionBlock {
		t.Fatalf("名单里的拦截不给验证的机会，得到 %q", got)
	}
}

// 没配好人机验证时，identity 的核对会把任何令牌当通过（没选服务商就不核对）：这时交令牌不能放行来源。
func TestSolveChallengeRefusesWhenCaptchaNotConfigured(t *testing.T) {
	ctx := context.Background()
	ch := &fakeChallenger{ok: false, verifyOK: true}
	s, mr := challengeService(t, true, ch)
	if err := s.SolveChallenge(ctx, "198.51.100.7", "anything"); errs.As(err).Code != errs.Unavailable {
		t.Fatalf("没配好人机验证应回 Unavailable，得到 %v", err)
	}
	if ch.verified != 0 {
		t.Fatalf("没配好时不该去核对令牌，核对了 %d 次", ch.verified)
	}
	if len(mr.Keys()) != 0 {
		t.Fatalf("没配好时不该记为已通过：%v", mr.Keys())
	}
}

// 配置被撤掉以后，之前记下的「已通过」不再放行：退回直接拦。
func TestSolvedIgnoredOnceCaptchaUnconfigured(t *testing.T) {
	ctx := context.Background()
	ch := &fakeChallenger{ok: true, verifyOK: true}
	s, _ := challengeService(t, true, ch)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if err := s.SolveChallenge(ctx, "198.51.100.7", "tok"); err != nil {
		t.Fatal(err)
	}
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "x", ""); got != DecisionPass {
		t.Fatalf("验证通过后应放行，得到 %q", got)
	}
	ch.ok = false
	now = now.Add(challengeAvailTTL + time.Second) // 越过「配好了没有」的进程内缓存
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "x", ""); got != DecisionBlock {
		t.Fatalf("人机验证撤掉后应直接拦，得到 %q", got)
	}
}

// 来源不是一个地址（开发环境没有 nginx 时这个头是调用方自己填的）：不核对、不落 Redis 键。
func TestSolveChallengeRejectsNonAddressSource(t *testing.T) {
	ctx := context.Background()
	ch := &fakeChallenger{ok: true, verifyOK: true}
	s, mr := challengeService(t, true, ch)
	for _, src := range []string{"", "not-an-ip", "198.51.100.7:443", "198.51.100.0/24"} {
		if err := s.SolveChallenge(ctx, src, "tok"); err == nil {
			t.Fatalf("来源 %q 不是地址，应当拒绝", src)
		}
	}
	if ch.verified != 0 || len(mr.Keys()) != 0 {
		t.Fatalf("不该核对也不该落键：verified=%d keys=%v", ch.verified, mr.Keys())
	}
}

func TestSolveChallengeRejectsBadToken(t *testing.T) {
	ctx := context.Background()
	ch := &fakeChallenger{ok: true, verifyOK: false}
	s, mr := challengeService(t, true, ch)
	if err := s.SolveChallenge(ctx, "198.51.100.7", "bad"); err == nil {
		t.Fatal("令牌不对应当报错")
	}
	if len(mr.Keys()) != 0 {
		t.Fatalf("验证失败不该记为已通过：%v", mr.Keys())
	}
}

func TestMonitorModeNeverChallenges(t *testing.T) {
	ctx := context.Background()
	s, _ := challengeService(t, true, &fakeChallenger{ok: true})
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeMonitor, SiteIPPerMinute: 1, SiteChallenge: true}, nil))
	if got := s.Check(ctx, ScopeSite, "198.51.100.7", "x", ""); got != DecisionPass {
		t.Fatalf("监控模式只记录，得到 %q", got)
	}
}

func TestMissingPortsListsChallenger(t *testing.T) {
	s := New(nil, nil, nil)
	found := false
	for _, p := range s.MissingPorts() {
		if p == "Challenger" {
			found = true
		}
	}
	if !found {
		t.Fatal("漏接 Challenger 应启动即失败")
	}
}

package service

import (
	"context"
	"sync"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

// 异常来源先过人机验证：网站入口命中「按来源 IP 的每分钟上限」「机房与云厂商」「公开扫描器」时，拦截模式下不直接回「操作太频繁」，
// 而是回 captcha_required，前端弹出人机验证，过了以后这个来源 IP 在 solvedTTL 内不再被这三类规则拦。
// 名单（IP、UA、令牌的 deny）命中仍然直接拦，不给验证的机会。没配好人机验证时退回直接拦。

const (
	solvedTTL         = 15 * time.Minute
	challengeAvailTTL = 30 * time.Second
	solvePerMinute    = 10
)

// Challenger 是人机验证的能力；identity service 满足它（经 app 装配）。
type Challenger interface {
	// ChallengeConfig 返回前端要渲染的人机验证；ok 为 false 表示没配好（provider、site key、secret 不全）。
	ChallengeConfig(ctx context.Context) (provider, siteKey string, ok bool, err error)
	// VerifyChallenge 核对前端拿到的令牌。
	VerifyChallenge(ctx context.Context, token string) error
}

// UseChallenger 接上人机验证（装配时调用）；MissingPorts 要求必须接。
func (s *Service) UseChallenger(c Challenger) { s.challenger = c }

type availMemo struct {
	mu  sync.Mutex
	ok  bool
	exp time.Time
}

func solvedKey(ip string) string { return "guard:solved:" + ip }

// challengeable 判断这个命中原因能不能用验证代替拦截：只有按量与按来源网络的几类，名单命中不行。
func challengeable(reason string) bool {
	return reason == ReasonRateIP || reason == ReasonDatacenterIP || reason == ReasonScannerIP
}

// challengeAvailable 人机验证配好了没有；进程内缓存 challengeAvailTTL，不在每次命中上读库。
func (s *Service) challengeAvailable(ctx context.Context) bool {
	if s.challenger == nil {
		return false
	}
	m := &s.avail
	m.mu.Lock()
	defer m.mu.Unlock()
	now := s.clock()
	if now.Before(m.exp) {
		return m.ok
	}
	_, _, ok, err := s.challenger.ChallengeConfig(ctx)
	m.ok = err == nil && ok
	m.exp = now.Add(challengeAvailTTL)
	return m.ok
}

// isSolved 这个来源 IP 最近过了人机验证。读不到 Redis 当作没过。
func (s *Service) isSolved(ctx context.Context, ip string) bool {
	if s.redis == nil || ip == "" {
		return false
	}
	n, err := s.redis.Exists(ctx, solvedKey(ip)).Result()
	return err == nil && n > 0
}

// ChallengeConfig 给前端的挑战配置；没配好返回 ok=false。
func (s *Service) ChallengeConfig(ctx context.Context) (provider, siteKey string, ok bool, err error) {
	if s.challenger == nil {
		return "", "", false, nil
	}
	return s.challenger.ChallengeConfig(ctx)
}

// SolveChallenge 核对令牌，通过就把这个来源 IP 记为已通过 solvedTTL。按来源 IP 每分钟限次，防止拿它当验证码的探测口。
func (s *Service) SolveChallenge(ctx context.Context, ip, token string) error {
	if s.challenger == nil || s.redis == nil || ip == "" {
		return errs.New(errs.Unavailable)
	}
	if s.lim != nil {
		if err := s.lim.Allow(ctx, ratelimit.PerMinute("guard_solve_ip", solvePerMinute).StrictMode(), ip); err != nil {
			return err
		}
	}
	if err := s.challenger.VerifyChallenge(ctx, token); err != nil {
		return err
	}
	if err := s.redis.Set(ctx, solvedKey(ip), "1", solvedTTL).Err(); err != nil {
		return errs.Wrap(errs.Unavailable, err)
	}
	return nil
}

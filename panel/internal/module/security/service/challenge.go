package service

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 异常来源先过人机验证：网站入口命中「按来源 IP 的每分钟上限」「机房与云厂商」「公开扫描器」时，拦截模式下不直接回「操作太频繁」，
// 而是回 captcha_required，前端弹出人机验证，过了以后这个来源 IP 在 solvedTTL 内不再被这三类规则拦。
// 名单（IP、UA、令牌的 deny）命中仍然直接拦，不给验证的机会。没配好人机验证时退回直接拦。

const (
	solvedTTL         = 15 * time.Minute
	challengeAvailTTL = 30 * time.Second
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

// SolveChallenge 核对令牌，通过就把这个来源 IP 记为已通过 solvedTTL。限流在 handler（两个引擎的挑战路由都挂），这里不再重复。
//
// 放行谁只看请求的来源 IP（引擎只信 nginx 覆写的 X-Real-IP，见 panel-http.md「来源地址」），请求体里没有地址，所以放行不了别人的来源。
// 人机验证没配好（服务商、site key、secret 不全）时不核对、不放行：Challenger.VerifyChallenge 在没选服务商时直接返回 nil
// （identity 的 verifyToken 把「没开」当通过），不先看配置的话，任何人交一个随便写的令牌都能把自己记成已通过。
func (s *Service) SolveChallenge(ctx context.Context, ip, token string) error {
	if s.challenger == nil || s.redis == nil {
		return errs.New(errs.Unavailable)
	}
	// 来源必须是一个地址：它要进 Redis 键，不收别的串（开发环境没有 nginx 时这个头是调用方自己填的）
	if _, err := netip.ParseAddr(ip); err != nil {
		return errs.New(errs.Unavailable)
	}
	_, _, ok, err := s.challenger.ChallengeConfig(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errs.New(errs.Unavailable)
	}
	if err := s.challenger.VerifyChallenge(ctx, token); err != nil {
		return err
	}
	if err := s.redis.Set(ctx, solvedKey(ip), "1", solvedTTL).Err(); err != nil {
		return errs.Wrap(errs.Unavailable, err)
	}
	return nil
}

package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// fillOwners 给带令牌的拦截记录标上令牌主人（2026-11-13，用户「拦截/告警/谁被封」要能一眼看到是谁）。
// 一页最多两条 SQL（令牌认主人、补邮箱）；尽力而为：端口没接或读失败只记日志，列表照常返回。
func (s *Service) fillOwners(ctx context.Context, events []Event) {
	if s.blockedSubs == nil {
		return
	}
	seen := map[string]bool{}
	hashes := make([]string, 0, len(events))
	for _, e := range events {
		if e.TokenHash != "" && !seen[e.TokenHash] {
			seen[e.TokenHash] = true
			hashes = append(hashes, e.TokenHash)
		}
	}
	if len(hashes) == 0 {
		return
	}
	owners, err := s.blockedSubs.TokenOwners(ctx, hashes)
	if err != nil {
		plog.From(ctx).Warn("拦截记录认令牌主人失败", zap.Error(err))
		return
	}
	if len(owners) == 0 {
		return
	}
	var emails map[uuid.UUID]string
	if s.dir != nil {
		ids := make([]uuid.UUID, 0, len(owners))
		dup := map[uuid.UUID]bool{}
		for _, id := range owners {
			if !dup[id] {
				dup[id] = true
				ids = append(ids, id)
			}
		}
		if emails, err = s.dir.Emails(ctx, ids); err != nil {
			plog.From(ctx).Warn("拦截记录补邮箱失败", zap.Error(err))
		}
	}
	for i := range events {
		id, ok := owners[events[i].TokenHash]
		if !ok {
			continue
		}
		events[i].UserID = &id
		events[i].Email = emails[id]
	}
}

// hitVerdicts 是并进访问日志的处置结果：真的拦下、换了假订阅、要求先验证。只记录或「本应拦」的不算（请求照常放行了）。
var hitVerdicts = []string{VerdictBlocked, VerdictHoneypot, VerdictChallenged}

// HitQuery 是访问日志「被拦截」一路的筛选。
type HitQuery struct {
	// IP 非空时按来源 IP 精确匹配
	IP string
	// FilterUsers 为真时只看这些用户名下令牌的拉取（按令牌哈希认；网站范围的拦截没有令牌，认不出人）
	FilterUsers bool
	UserIDs     []uuid.UUID
	Limit       int
}

// HitEvent 是一条被拦的请求；UserID 是令牌主人（认不出为空）。邮箱由调用方补。
type HitEvent struct {
	At        time.Time
	RequestID *string
	Scope     string
	Verdict   string
	Reason    string
	IP        string
	UserAgent string
	UserID    *uuid.UUID
}

// HitEvents 给访问日志（identity 的 AccessLog）取被拦的请求（2026-11-13，用户「拦截/告警/谁被封」：被拦的请求要在访问日志里看得到）。
// 按账号筛时先经 BlockedSubs 取他名下的令牌哈希；端口没接时按账号筛一条都没有、不按账号时照常列但不标人。
func (s *Service) HitEvents(ctx context.Context, q HitQuery) ([]HitEvent, error) {
	f := repo.HitFilter{Verdicts: hitVerdicts, IP: q.IP, Limit: q.Limit}
	if q.FilterUsers {
		if len(q.UserIDs) == 0 || s.blockedSubs == nil {
			return nil, nil
		}
		hashes, err := s.blockedSubs.TokenHashesByUsers(ctx, q.UserIDs)
		if err != nil {
			return nil, err
		}
		if len(hashes) == 0 {
			return nil, nil
		}
		f.FilterTokens, f.Tokens = true, hashes
	}
	rows, err := s.repo.HitEvents(ctx, f)
	if err != nil {
		return nil, err
	}
	events := make([]Event, 0, len(rows))
	for _, e := range rows {
		events = append(events, Event{At: e.At, RequestID: e.RequestID, Scope: e.Scope, Verdict: e.Verdict, Reason: e.Reason, IP: e.IP, UserAgent: e.UserAgent, TokenHash: e.TokenHash})
	}
	s.fillOwners(ctx, events)
	out := make([]HitEvent, 0, len(events))
	for _, e := range events {
		out = append(out, HitEvent{At: e.At, RequestID: e.RequestID, Scope: e.Scope, Verdict: e.Verdict, Reason: e.Reason, IP: e.IP, UserAgent: e.UserAgent, UserID: e.UserID})
	}
	return out, nil
}

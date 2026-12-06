package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/google/uuid"
)

// BlockedToken 是防御中心名单拦下一次带令牌的拉取后，用来写「拦截报告」的那份订阅的事实（2026-11-13 用户「按方案做」）。
// 只回令牌真的能用（凭据有效或在宽限内、订阅生效或过期可救回）的；不含令牌与链接。
type BlockedToken struct {
	UserID    uuid.UUID
	PlanName  string
	Expired   bool
	PeriodEnd time.Time
	Permanent bool
	// Unlimited 为真时 RemainingBytes 无意义
	Unlimited      bool
	RemainingBytes int64
}

// BlockedTokenOwner 按令牌哈希（sha256 的十六进制，与防御中心的 TokenHash 同口径）找回那份订阅；
// 令牌不存在、已失效、订阅已停用都回 false。只读一行（与拉取同一条 SQL），不写拉取日志。
func (s *Service) BlockedTokenOwner(ctx context.Context, hashHex string) (BlockedToken, bool, error) {
	sum, err := hex.DecodeString(hashHex)
	if err != nil || len(sum) != 32 {
		return BlockedToken{}, false, nil
	}
	now := s.clock()
	row, found, err := s.repo.PullByTokenHash(ctx, sum, now)
	if err != nil || !found {
		return BlockedToken{}, false, subErr(err)
	}
	v := verdictOf(row.CredentialStatus, row.GraceUntil, StateAt(row.Status, row.PeriodEnd, row.RenewalClosedAt, row.ActivationPending, now), now)
	if v == pullDenied {
		return BlockedToken{}, false, nil
	}
	out := BlockedToken{
		UserID: row.UserID, PlanName: s.planNames.get(ctx, s.catalog, row.PlanID, now),
		Expired: v == pullExpired, PeriodEnd: row.PeriodEnd, Permanent: row.Permanent, Unlimited: row.TrafficLimit == nil,
	}
	if row.TrafficLimit != nil {
		out.RemainingBytes = *row.TrafficLimit
		if row.TrafficBonus != nil {
			out.RemainingBytes += *row.TrafficBonus
		}
		if row.TrafficConsumed != nil {
			out.RemainingBytes -= *row.TrafficConsumed
		}
		if out.RemainingBytes < 0 {
			out.RemainingBytes = 0
		}
	}
	return out, true, nil
}

// tokenOwnersMax 是一次按令牌哈希反查主人最多收的个数（防御事件一页、访问日志一页都远小于它）。
const tokenOwnersMax = 500

// TokenOwners 按令牌哈希（十六进制，同 BlockedTokenOwner）批量找订阅主人，含已吊销的凭据；
// 给防御中心的拦截记录与访问日志标「是谁」。认不出的哈希不在结果里。一条 SQL。
func (s *Service) TokenOwners(ctx context.Context, hexes []string) (map[string]uuid.UUID, error) {
	out := map[string]uuid.UUID{}
	sums := make([][]byte, 0, len(hexes))
	for _, h := range hexes {
		if len(sums) >= tokenOwnersMax {
			break
		}
		if b, err := hex.DecodeString(h); err == nil && len(b) == 32 {
			sums = append(sums, b)
		}
	}
	rows, err := s.repo.TokenOwners(ctx, sums)
	if err != nil {
		return nil, subErr(err)
	}
	for k, id := range rows {
		out[hex.EncodeToString([]byte(k))] = id
	}
	return out, nil
}

// UserIDBySubToken 实现 identity 的 OpsSubscriptions：后台用户搜索里贴订阅令牌或整条链接时找订阅主人。
// 令牌取法与分销中心搜索同口径（tokenFromLink：去域名、路径前缀、扩展名与查询串）；短于 minTokenLen 的不查库。
// 只按 SHA-256 在 token_hash 唯一索引上等值查（与 TokenOwners 同一条 SQL，含已吊销的旧链接）：
// 哈希不保留令牌的前缀关系，前缀与差一位的令牌查不到；耗时只看查没查到（存在与否本来就是要回的结果），与令牌前缀无关。
func (s *Service) UserIDBySubToken(ctx context.Context, q string) (uuid.UUID, bool, error) {
	token := tokenFromLink(q)
	if len(token) < minTokenLen {
		return uuid.Nil, false, nil
	}
	sum := sha256.Sum256([]byte(token))
	rows, err := s.repo.TokenOwners(ctx, [][]byte{sum[:]})
	if err != nil {
		return uuid.Nil, false, subErr(err)
	}
	for h, id := range rows {
		if hmac.Equal([]byte(h), sum[:]) {
			return id, true, nil
		}
	}
	return uuid.Nil, false, nil
}

// tokenHashesMax 是按用户取令牌哈希最多回几个（访问日志按账号筛被拦记录用；一个人通常只有几条凭据）。
const tokenHashesMax = 2000

// TokenHashesByUsers 取这些用户名下全部凭据（含已吊销）的令牌哈希（十六进制），最多 tokenHashesMax 个。
func (s *Service) TokenHashesByUsers(ctx context.Context, userIDs []uuid.UUID) ([]string, error) {
	rows, err := s.repo.TokenHashesByUsers(ctx, userIDs, tokenHashesMax)
	if err != nil {
		return nil, subErr(err)
	}
	out := make([]string, 0, len(rows))
	for _, b := range rows {
		out = append(out, hex.EncodeToString(b))
	}
	return out, nil
}

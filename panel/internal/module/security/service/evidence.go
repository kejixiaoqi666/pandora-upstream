package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/authn"
)

// 证据快照的内容与差异比较。

// evidenceDays 是快照里带的每日拉取天数。
const evidenceDays = 30

func hexOf(b []byte) string { return hex.EncodeToString(b) }

// buildEvidence 收集一个账号此刻的证据：判定、命中的规则（含各自的证据）、最近 30 天每日拉取。
// 不放令牌、不放完整 IP 清单（规则命中里的证据只有计数）。
func (s *Service) buildEvidence(ctx context.Context, userID uuid.UUID) (map[string]any, error) {
	now := s.clock()
	ev := map[string]any{"user_id": userID.String(), "email": s.emailOf(ctx, userID), "taken_at": now.UTC().Format(time.RFC3339)}
	v, err := s.repo.VerdictOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	if v != nil {
		ev["verdict"] = map[string]any{"verdict": v.Verdict, "score": v.Score, "rules": v.Rules, "strong": v.Strong}
	}
	hits, err := s.repo.HitsOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	hs := make([]any, 0, len(hits))
	for _, h := range hits {
		var detail any
		_ = json.Unmarshal([]byte(h.Evidence), &detail)
		d, _ := RuleDefOf(h.RuleCode)
		hs = append(hs, map[string]any{"code": h.RuleCode, "name": d.Name, "score": h.Score, "evidence": detail})
	}
	ev["hits"] = hs
	day := time.Date(now.In(beijing).Year(), now.In(beijing).Month(), now.In(beijing).Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(evidenceDays - 1))
	daily, err := s.repo.PullDailyOf(ctx, userID, day)
	if err != nil {
		return nil, err
	}
	ds := make([]any, 0, len(daily))
	for _, d := range daily {
		ds = append(ds, map[string]any{"day": d.Day.Format("2006-01-02"), "pulls": d.Pulls, "failures": d.Failures, "ips": d.IPs})
	}
	ev["daily"] = ds
	return ev, nil
}

// snapshotLocked 给案件存一份快照（调用方负责事务）。
func (s *Service) snapshotLocked(ctx context.Context, caseID, userID uuid.UUID) error {
	ev, err := s.buildEvidence(ctx, userID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	canon, sum := canonicalEvidence(raw)
	if sum == nil {
		return fmt.Errorf("guard: 证据无法规范化")
	}
	sn := model.CaseSnapshot{CaseID: caseID, Evidence: string(canon), SHA256: sum}
	if p, ok := principalID(ctx); ok {
		sn.TakenBy = &p
	}
	return s.repo.AddSnapshot(ctx, &sn)
}

// diffJSON 逐键比较两棵 JSON：对象按键递归，数组整体比较，返回有变化的路径（按路径排序）。
func diffJSON(path string, a, b any) []DiffEntry {
	ma, aok := a.(map[string]any)
	mb, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]struct{}{}
		for k := range ma {
			keys[k] = struct{}{}
		}
		for k := range mb {
			keys[k] = struct{}{}
		}
		names := make([]string, 0, len(keys))
		for k := range keys {
			names = append(names, k)
		}
		sort.Strings(names)
		var out []DiffEntry
		for _, k := range names {
			p := k
			if path != "" {
				p = path + "." + k
			}
			out = append(out, diffJSON(p, ma[k], mb[k])...)
		}
		return out
	}
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	if string(ra) == string(rb) {
		return nil
	}
	return []DiffEntry{{Path: path, From: ra, To: rb}}
}

// principalID 取当前登录主体的用户 id。
func principalID(ctx context.Context) (uuid.UUID, bool) {
	p, ok := authn.From(ctx)
	if !ok {
		return uuid.Nil, false
	}
	return p.UserID, true
}

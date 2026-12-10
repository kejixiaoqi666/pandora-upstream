package service

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 账号判定的读与人工复核。判定本身由 RunBehavior 算，这里只读、只打复核标记。

// HitView 是账号命中的一条规则。
type HitView struct {
	Code     string
	Name     string
	Family   string
	Score    int
	Evidence json.RawMessage
	Since    time.Time
}

// VerdictView 是一个被标记的账号。
type VerdictView struct {
	UserID               uuid.UUID
	Email                string
	Verdict              string
	Score                int
	Rules                int
	Strong               bool
	Disposition          string
	PrimaryTrack         string
	LeakScore            int
	AbuseScore           int
	ResellScore          int
	ManualReviewRequired bool
	ArchiveOnlyNote      string
	V2Evidence           json.RawMessage
	UpdatedAt            time.Time
	Review               string // confirmed / false_positive / 空
	ReviewedAt           *time.Time
	ReviewedUntil        *time.Time
	OpenCase             *uuid.UUID
	Hits                 []HitView
}

func parseV2EvidenceRaw(raw string) json.RawMessage {
	if raw == "" || raw == "{}" || raw == "null" {
		return nil
	}
	return json.RawMessage(raw)
}

func verdictViewFrom(v model.Verdict, email string, hits []model.RuleHit, openCase *uuid.UUID) VerdictView {
	vv := VerdictView{
		UserID:               v.UserID,
		Email:                email,
		Verdict:              v.Verdict,
		Score:                v.Score,
		Rules:                v.Rules,
		Strong:               v.Strong,
		Disposition:          v.Disposition,
		PrimaryTrack:         v.PrimaryTrack,
		LeakScore:            v.LeakScore,
		AbuseScore:           v.AbuseScore,
		ResellScore:          v.ResellScore,
		ManualReviewRequired: v.ManualReviewRequired,
		ArchiveOnlyNote:      v.ArchiveOnlyNote,
		V2Evidence:           parseV2EvidenceRaw(v.V2Evidence),
		UpdatedAt:            v.UpdatedAt,
		ReviewedAt:           v.ReviewedAt,
		ReviewedUntil:        v.ReviewedUntil,
		OpenCase:             openCase,
		Hits:                 hitViews(hits),
	}
	if v.Review != nil {
		vv.Review = *v.Review
	}
	return vv
}

func hitViews(rows []model.RuleHit) []HitView {
	out := make([]HitView, 0, len(rows))
	for _, h := range rows {
		d, _ := RuleDefOf(h.RuleCode)
		name := d.Name
		if name == "" {
			name = h.RuleCode
		}
		out = append(out, HitView{Code: h.RuleCode, Name: name, Family: d.Family, Score: h.Score, Evidence: json.RawMessage(h.Evidence), Since: h.FirstSeen})
	}
	return out
}

// ListVerdicts 分页列被标记的账号，分高的在前。pending 为真只要待处理的（没复核过，或误报标记已过期）。
func (s *Service) ListVerdicts(ctx context.Context, verdict string, pending bool, limit, offset int) ([]VerdictView, int64, error) {
	if verdict != "" && verdict != VerdictWatch && verdict != VerdictWouldBan {
		return nil, 0, errs.Invalid(map[string]string{"verdict": "只能是 watch 或 would_ban"})
	}
	rows, total, err := s.repo.ListVerdicts(ctx, repoVerdictFilter(verdict, pending, limit, offset), s.clock())
	if err != nil {
		return nil, 0, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, v := range rows {
		ids = append(ids, v.UserID)
	}
	hits, err := s.repo.HitsOfUsers(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	hitsOf := map[uuid.UUID][]model.RuleHit{}
	for _, h := range hits {
		hitsOf[h.UserID] = append(hitsOf[h.UserID], h)
	}
	open, err := s.repo.OpenCaseOf(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	emails := s.emailsOf(ctx, ids)
	out := make([]VerdictView, 0, len(rows))
	for _, v := range rows {
		var openID *uuid.UUID
		if id, ok := open[v.UserID]; ok {
			idc := id
			openID = &idc
		}
		out = append(out, verdictViewFrom(v, emails[v.UserID], hitsOf[v.UserID], openID))
	}
	return out, total, nil
}

// ReviewVerdict 给账号的判定打复核标记（confirmed 属实 / false_positive 误报）或清除（空串）。账号当前没有判定时回 404。
func (s *Service) ReviewVerdict(ctx context.Context, userID uuid.UUID, review string) error {
	if review != CaseConfirmed && review != CaseFalsePositive && review != "" {
		return errs.Invalid(map[string]string{"review": "只能是 confirmed、false_positive，或空（清除标记）"})
	}
	now := s.clock()
	// 标记与审计同一个事务：审计写不进去，标记也不落库
	return s.inTx(ctx, func(ctx context.Context) error {
		var ok bool
		var err error
		switch review {
		case CaseConfirmed:
			ok, err = s.repo.MarkReview(ctx, userID, CaseConfirmed, now, now.Add(100*365*24*time.Hour))
		case CaseFalsePositive:
			ok, err = s.repo.MarkReview(ctx, userID, CaseFalsePositive, now, now.Add(falsePositiveFor))
		default:
			v, e := s.repo.VerdictOf(ctx, userID)
			if e != nil {
				return e
			}
			if v == nil {
				return errs.New(errs.NotFound)
			}
			ok, err = true, s.repo.ClearReview(ctx, userID)
		}
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		uid := userID
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionVerdictMark, ResourceType: "user", ResourceID: &uid, Data: map[string]any{"review": review}})
	})
}

// RuleStat 是规则目录加当前命中的账号数。
type RuleStat struct {
	RuleDef
	Accounts int64
}

// RuleCatalog 返回规则目录和每条规则当前命中的账号数。
func (s *Service) RuleCatalog(ctx context.Context) ([]RuleStat, error) {
	counts, err := s.repo.CountRuleHitsByCode(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]RuleStat, 0, len(RuleDefs))
	for _, d := range RuleDefs {
		out = append(out, RuleStat{RuleDef: d, Accounts: counts[d.Code]})
	}
	return out, nil
}

// Attention 是「待处理」条的数字：后台总览顶部和侧栏角标都读它。
type Attention struct {
	Watch      int64 // 待处理的观察账号
	WouldBan   int64 // 待处理的本应拉黑账号
	OpenCases  int64
	Challenged int64 // 最近 24 小时要求人机验证的次数
	WouldBlock int64 // 最近 24 小时本应拦截的次数（监控模式）或已拦截（拦截模式）
}

// Attention 汇总待处理数字。
func (s *Service) Attention(ctx context.Context) (Attention, error) {
	var a Attention
	var err error
	if a.Watch, a.WouldBan, err = s.repo.CountPendingVerdicts(ctx, s.clock()); err != nil {
		return a, err
	}
	if a.OpenCases, err = s.repo.CountOpenCases(ctx); err != nil {
		return a, err
	}
	hours, err := s.repo.HourlySince(ctx, s.clock().Add(-24*time.Hour))
	if err != nil {
		return a, err
	}
	for _, h := range hours {
		switch h.Verdict {
		case VerdictChallenged:
			a.Challenged += h.N
		case VerdictWouldBlock, VerdictBlocked:
			a.WouldBlock += h.N
		}
	}
	return a, nil
}

// PullDay 是一个账号一天的拉取汇总。
type PullDay struct {
	Day      string
	Pulls    int
	Failures int
	IPs      int
}

// PullHistory 读一个账号最近 days 天（1 到 400）每日拉取，日期从旧到新。
func (s *Service) PullHistory(ctx context.Context, userID uuid.UUID, days int) ([]PullDay, error) {
	if days < 1 || days > 400 {
		return nil, errs.Invalid(map[string]string{"days": "填 1 到 400"})
	}
	now := s.clock().In(beijing)
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))
	rows, err := s.repo.PullDailyOf(ctx, userID, since)
	if err != nil {
		return nil, err
	}
	out := make([]PullDay, 0, len(rows))
	for _, r := range rows {
		out = append(out, PullDay{Day: r.Day.Format("2006-01-02"), Pulls: r.Pulls, Failures: r.Failures, IPs: r.IPs})
	}
	return out, nil
}

func repoVerdictFilter(verdict string, pending bool, limit, offset int) repo.VerdictFilter {
	return repo.VerdictFilter{Verdict: verdict, Pending: pending, Limit: limit, Offset: offset}
}

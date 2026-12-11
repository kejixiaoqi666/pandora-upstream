package service

import (
	"context"
	"sort"
	"strings"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// accessCategoryRules 是审计动作到展示分类的唯一映射；按顺序匹配前缀，先命中的分类生效，所以顺序有意义。
var accessCategoryRules = []struct {
	category string
	prefixes []string
}{
	{"login", []string{"user.login", "auth.quick_login", "auth.mail_link_login"}},
	{"register", []string{"user.registered"}},
	{"reset_password", []string{"user.password", "user.reset"}},
	{"order", []string{"order."}},
	{"admin", []string{"node.", "route_group.", "admin.", "server.", "plan.", "payment_provider."}},
	{"payment", []string{"payment"}},
	{"ticket", []string{"ticket."}},
}

// categoryFromAction 把审计 action 归到展示分类。
func categoryFromAction(action string) string {
	for _, rule := range accessCategoryRules {
		for _, p := range rule.prefixes {
			if strings.HasPrefix(action, p) {
				return rule.category
			}
		}
	}
	return "other"
}

// auditCategoryFilter 把分类翻成审计查询用的 include / exclude 前缀。
func auditCategoryFilter(category string) (include, exclude []string, ok bool) {
	if category == "" {
		return nil, nil, true
	}
	var earlier []string
	for _, rule := range accessCategoryRules {
		if rule.category == category {
			return rule.prefixes, earlier, true
		}
		earlier = append(earlier, rule.prefixes...)
	}
	if category == "other" {
		return nil, earlier, true
	}
	return nil, nil, false
}

// clusterRisk 给同源 IP 聚类定风险等级。registered 是在这个 IP 上注册的账号数：达到共用出口界线（CDN、公司或移动网络出口）
// 时不判人，一律 low、由 SharedEgress 标出；其余账号数多判高，机房出口至少判中（机房本身不等于批量注册，真正的批量注册靠账号数）。
func clusterRisk(accounts int, kind string, registered int) string {
	switch {
	case isSharedEgress(registered):
		return "low"
	case accounts >= 5:
		return "high"
	case accounts >= 3 || kind == "datacenter":
		return "mid"
	default:
		return "low"
	}
}

// isSharedEgress 报告一个来源 IP 上的注册数是否达到共用出口的界线。
func isSharedEgress(registered int) bool { return registered >= auditsvc.SharedEgressRegistrations }

// accessTarget 只认登录失败，别的匿名事件（如 session.refresh_reuse）不挂到人身上。
func accessTarget(a auditsvc.AccessEvent) *uuid.UUID {
	if a.ActorID == nil && a.Action == auditsvc.ActionLoginFailed && a.ResourceType == "user" && a.ResourceID != nil {
		id := *a.ResourceID
		return &id
	}
	return nil
}

func riskRank(r string) int {
	switch r {
	case "high":
		return 3
	case "mid":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

// higherRisk 按 high > mid > low > "" 返回较高的一档。
func higherRisk(a, b string) string {
	if riskRank(a) >= riskRank(b) {
		return a
	}
	return b
}

// accessBlocked 是访问明细里「被拦截」那一路的分类：防御中心真拦下（拦截、换假订阅、要求先验证）的请求（2026-11-13）。
// 行的动作是 guard.<范围>（subscription / site），结果是处置（blocked / honeypot / challenged），Reason 是命中原因。
const accessBlocked = "blocked"

// accessAuditOnly 只看审计那一路（各类操作），不并订阅拉取与被拦截：后台 IP 画像的「最近操作」用，
// 拉取与防御事件画像里另有，混进来会被高频拉取挤掉登录、下单这些（2026-12-11）。
const accessAuditOnly = "audit"

// accessMaxOffset 是访问明细最多往后翻的条数（加上每页上限 200 不超过 audit 单次最多取的 10000 行）。
const accessMaxOffset = 9800

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func accessTextOK(field, s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if strings.ContainsRune(s, 0) || len(s) > 200 {
		return errs.Invalid(map[string]string{field: "格式不正确或过长"})
	}
	return nil
}

// AccessLog 返回审计与订阅拉取归并后的访问明细（按时间倒序分页）。
func (s *Service) AccessLog(ctx context.Context, q AccessLogQuery) ([]AccessItem, error) {
	limit := q.Limit
	if limit < 1 || limit > 200 {
		limit = 50
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	// 两路各取 limit+offset 条再归并切页，offset 不设上限会让一次请求扫无界的行
	if offset > accessMaxOffset {
		return nil, errs.Invalid(map[string]string{"offset": "最多往后翻 9800 条，请加筛选条件缩小范围"})
	}
	category := strings.ToLower(strings.TrimSpace(q.Category))
	outcome := strings.ToLower(strings.TrimSpace(q.Outcome))

	include, exclude, known := auditCategoryFilter(category)
	if !known && category != "subscribe" && category != accessBlocked && category != accessAuditOnly {
		return nil, errs.Invalid(map[string]string{"category": "不认识的分类"})
	}
	switch outcome {
	case "", "success", "failure", "denied", "partial", "error":
	default:
		return nil, errs.Invalid(map[string]string{"outcome": "只支持 success、failure、denied、partial 或 error"})
	}
	ip := strings.TrimSpace(q.IP)
	if err := accessTextOK("ip", ip); err != nil {
		return nil, err
	}
	user := strings.TrimSpace(q.User)
	if err := accessTextOK("user", user); err != nil {
		return nil, err
	}

	var filterActors bool
	var actorIDs []uuid.UUID
	if user != "" {
		if id, err := uuid.Parse(user); err == nil {
			filterActors = true
			actorIDs = []uuid.UUID{id}
		} else {
			ids, err := s.repo.IDsByEmailLike(ctx, user, 1000)
			if err != nil {
				return nil, err
			}
			filterActors = true
			actorIDs = ids
		}
	}

	fetchLimit := limit + offset
	var err error
	var audits []auditsvc.AccessEvent
	var fetches []FetchRecord
	var hits []BlockedHit

	if category != "subscribe" && category != accessBlocked {
		var inc, exc []string
		if category != "" {
			inc, exc = include, exclude
		}
		qAudit := auditsvc.AccessQuery{
			Include:      nonNilStrings(inc),
			Exclude:      nonNilStrings(exc),
			IP:           ip,
			FilterActors: filterActors,
			ActorIDs:     actorIDs,
			Outcome:      outcome,
			Limit:        fetchLimit,
		}
		if filterActors {
			qAudit.TargetActions = []string{auditsvc.ActionLoginFailed}
		}
		audits, err = s.ops.AccessEvents(ctx, qAudit)
		if err != nil {
			return nil, err
		}
	}

	includeFetches := outcome == "" || outcome == "success" || outcome == "error"
	if (category == "" || category == "subscribe") && includeFetches {
		subs, err := s.needSubs()
		if err != nil {
			return nil, err
		}
		fetches, err = subs.Fetches(ctx, FetchQuery{
			IP:          ip,
			FilterUsers: filterActors,
			UserIDs:     actorIDs,
			Outcome:     outcome,
			Limit:       fetchLimit,
		})
		if err != nil {
			return nil, err
		}
	}

	// 被拦截的请求算非成功（「仅错误」分段带上它）；没装配（只在测试里）就不并
	includeHits := outcome == "" || outcome == "error"
	if (category == "" || category == accessBlocked) && includeHits && s.blocks != nil {
		hits, err = s.blocks.BlockedHits(ctx, BlockedHitQuery{IP: ip, FilterUsers: filterActors, UserIDs: actorIDs, Limit: fetchLimit})
		if err != nil {
			return nil, err
		}
	}

	items := make([]AccessItem, 0, len(audits)+len(fetches)+len(hits))
	for _, a := range audits {
		items = append(items, AccessItem{
			Category:     categoryFromAction(a.Action),
			Action:       a.Action,
			RequestID:    a.RequestID,
			Outcome:      a.Outcome,
			IP:           a.IP,
			UserAgent:    a.UserAgent,
			UserID:       a.ActorID,
			TargetUserID: accessTarget(a),
			At:           a.At,
			Ops:          a.Ops,
		})
	}
	for _, f := range fetches {
		items = append(items, AccessItem{
			Category:  "subscribe",
			Action:    "subscription.fetch",
			RequestID: f.RequestID,
			Outcome:   f.Result,
			IP:        f.IP,
			UserAgent: f.UserAgent,
			UserID:    f.UserID,
			At:        f.At,
			Ops:       f.Ops,
		})
	}
	for _, h := range hits {
		items = append(items, AccessItem{
			Category:  accessBlocked,
			Action:    "guard." + h.Scope,
			RequestID: h.RequestID,
			Outcome:   h.Verdict,
			Reason:    h.Reason,
			IP:        h.IP,
			UserAgent: h.UserAgent,
			UserID:    h.UserID,
			At:        h.At,
		})
	}

	sort.SliceStable(items, func(i, j int) bool {
		return items[i].At.After(items[j].At)
	})
	if offset > 0 && offset < len(items) {
		items = items[offset:]
	} else if offset > 0 {
		items = items[:0]
	}
	if len(items) > limit {
		items = items[:limit]
	}

	pageIDSet := make(map[uuid.UUID]struct{})
	for _, it := range items {
		if it.UserID != nil {
			pageIDSet[*it.UserID] = struct{}{}
		}
		if it.TargetUserID != nil {
			pageIDSet[*it.TargetUserID] = struct{}{}
		}
	}
	if len(pageIDSet) > 0 {
		pageIDs := make([]uuid.UUID, 0, len(pageIDSet))
		for id := range pageIDSet {
			pageIDs = append(pageIDs, id)
		}
		emails, err := s.repo.Emails(ctx, pageIDs)
		if err != nil {
			return nil, err
		}
		for i := range items {
			if items[i].UserID != nil {
				items[i].UserEmail = emails[*items[i].UserID]
			}
			if items[i].TargetUserID != nil {
				items[i].TargetUserEmail = emails[*items[i].TargetUserID]
			}
		}
	}

	for i := range items {
		items[i].Geo, items[i].NetworkKind = s.locate(items[i].IP)
	}
	if items == nil {
		items = []AccessItem{}
	}
	return items, nil
}

package service

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

const (
	filterTextMax    = 200
	filterInviteeMax = 1_000_000
	// filterDomainMax 是 DNS 域名的长度上限
	filterDomainMax = 253
	// filterTrafficMax 是流量字节条件的上限（1 PiB）；filterPctMax 是已用比例条件的上限（超额可以超过 100%）
	filterTrafficMax = int64(1) << 50
	filterPctMax     = 1000
)

// userListQuery 校验后台用户列表的筛选并拼成 repo 查询条件；订阅类条件经 subscription 端口换成用户 id 集合。
func (s *Service) userListQuery(ctx context.Context, f UserFilter) (repo.UserListQuery, error) {
	q := repo.UserListQuery{GroupID: f.GroupID, NoGroup: f.NoGroup}
	fields := map[string]string{}

	if query, ok := cleanFilterText(f.Query, "q", fields); ok && query != "" {
		q.Pattern = repo.LikePattern(query)
		if id, err := uuid.Parse(query); err == nil {
			q.ExactID = &id
		} else if maybeSubToken(query) {
			// 用户来求助时常只发订阅链接：贴令牌或整条链接也能找到主人（subscription 只按令牌哈希精确匹配）
			subs, err := s.needSubs()
			if err != nil {
				return repo.UserListQuery{}, err
			}
			owner, ok, err := subs.UserIDBySubToken(ctx, query)
			if err != nil {
				return repo.UserListQuery{}, err
			}
			if ok {
				q.TokenOwnerID = &owner
			}
		}
	}
	for _, st := range f.Statuses {
		if st != StatusActive && st != StatusSuspended && st != StatusBanned && st != StatusDeleted {
			fields["status"] = "状态只能是 active、suspended、banned、deleted"
			break
		}
	}
	q.Statuses = f.Statuses
	if f.SubState != "" && f.SubState != "active" && f.SubState != "expired" && f.SubState != "none" {
		fields["sub_state"] = "订阅状态只能是 active、expired 或 none"
	}

	c := repo.IdentityCond{
		EmailVerified: f.EmailVerified,
		CreatedFrom:   f.CreatedFrom,
		CreatedTo:     f.CreatedTo,
		LastLoginFrom: f.LastLoginFrom,
		LastLoginTo:   f.LastLoginTo,
		NeverLoggedIn: f.NeverLoggedIn,
		HasReferrer:   f.HasReferrer,
		HasNote:       f.HasNote,
	}
	if f.CreatedFrom != nil && f.CreatedTo != nil && !f.CreatedFrom.Before(*f.CreatedTo) {
		fields["created_to"] = "结束时间要晚于开始时间"
	}
	if f.LastLoginFrom != nil && f.LastLoginTo != nil && !f.LastLoginFrom.Before(*f.LastLoginTo) {
		fields["last_login_to"] = "结束时间要晚于开始时间"
	}
	// 「从没登录过」与「最近登录在某区间」互相矛盾，一次只能选一边
	if f.NeverLoggedIn != nil && *f.NeverLoggedIn && (f.LastLoginFrom != nil || f.LastLoginTo != nil) {
		fields["never_logged_in"] = "从没登录过的用户没有最近登录时间，不能再限定登录时间"
	}
	if f.HasReferrer != nil && !*f.HasReferrer && strings.TrimSpace(f.Referrer) != "" {
		fields["referrer"] = "选了「没有邀请人」就不能再按邀请人筛"
	}
	if f.HasNote != nil && !*f.HasNote && strings.TrimSpace(f.Note) != "" {
		fields["note"] = "选了「没有备注」就不能再按备注内容筛"
	}

	if d := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(f.EmailDomain), "@")); d != "" {
		if !validDomain(d) {
			fields["email_domain"] = "邮箱域名只能含字母、数字、点和短横线，最长 253 个字符"
		}
		c.EmailDomain = d
	}
	if ref, ok := cleanFilterText(f.Referrer, "referrer", fields); ok && ref != "" {
		c.ReferrerPattern = repo.LikePattern(ref)
		if id, err := uuid.Parse(ref); err == nil {
			c.ReferrerExactID = &id
		}
	}
	if note, ok := cleanFilterText(f.Note, "note", fields); ok && note != "" {
		c.NotePattern = repo.LikePattern(note)
	}
	if f.InviteesMin < 0 || f.InviteesMin > filterInviteeMax {
		fields["invitees_min"] = "邀请人数只能是 1–1000000"
	}
	c.InviteesMin = f.InviteesMin

	sf := SubFilter{State: f.SubState, PlanID: f.PlanID, ExpireFrom: f.ExpireFrom, ExpireTo: f.ExpireTo}
	if f.ExpireFrom != nil && f.ExpireTo != nil && !f.ExpireFrom.Before(*f.ExpireTo) {
		fields["expire_to"] = "结束时间要晚于开始时间"
	}
	// 「没有订阅」与「按套餐、到期时间筛」互相矛盾
	if f.SubState == "none" && (f.PlanID != nil || f.ExpireFrom != nil || f.ExpireTo != nil) {
		fields["sub_state"] = "选了「没有订阅」就不能再按套餐或到期时间筛"
	}
	if f.BalanceMin != nil && f.BalanceMin.IsNegative() {
		fields["balance_min"] = "余额不会是负数"
	}
	if f.BalanceMax != nil && f.BalanceMax.IsNegative() {
		fields["balance_max"] = "余额不会是负数"
	}
	if f.BalanceMin != nil && f.BalanceMax != nil && f.BalanceMin.GreaterThan(*f.BalanceMax) {
		fields["balance_max"] = "上限不能小于下限"
	}
	checkTraffic(f, fields)
	if f.PaidMin != nil && f.PaidMin.IsNegative() {
		fields["paid_min"] = "累计付款不会是负数"
	}
	if f.PaidMax != nil && f.PaidMax.IsNegative() {
		fields["paid_max"] = "累计付款不会是负数"
	}
	if f.PaidMin != nil && f.PaidMax != nil && f.PaidMin.GreaterThan(*f.PaidMax) {
		fields["paid_max"] = "上限不能小于下限"
	}
	if len(fields) > 0 {
		return repo.UserListQuery{}, errs.Invalid(fields)
	}
	q.Identity = c

	if !sf.Empty() {
		subFilter, subIDs, subExclude, err := s.subIDs(ctx, sf)
		if err != nil {
			return repo.UserListQuery{}, err
		}
		q.SubFilter = subFilter
		q.SubIDs = subIDs
		q.SubExclude = subExclude
	}
	if f.Trial != nil {
		subs, err := s.needSubs()
		if err != nil {
			return repo.UserListQuery{}, err
		}
		ids, err := subs.TrialUserIDs(ctx)
		if err != nil {
			return repo.UserListQuery{}, err
		}
		q.Sets = append(q.Sets, repo.IDSet{IDs: ids, Exclude: !*f.Trial})
	}
	if f.BalanceMin != nil || f.BalanceMax != nil {
		wallets, err := s.needWallets()
		if err != nil {
			return repo.UserListQuery{}, err
		}
		ids, exclude, err := wallets.UserIDsByBalance(ctx, f.BalanceMin, f.BalanceMax)
		if err != nil {
			return repo.UserListQuery{}, err
		}
		q.Sets = append(q.Sets, repo.IDSet{IDs: ids, Exclude: exclude})
	}
	if tf := (TrafficFilter{UsedMin: f.TrafficUsedMin, UsedMax: f.TrafficUsedMax, PctMin: f.TrafficPctMin}); !tf.Empty() {
		subs, err := s.needSubs()
		if err != nil {
			return repo.UserListQuery{}, err
		}
		ids, err := subs.UserIDsByTraffic(ctx, tf)
		if err != nil {
			return repo.UserListQuery{}, err
		}
		q.Sets = append(q.Sets, repo.IDSet{IDs: ids})
	}
	if f.PaidMin != nil || f.PaidMax != nil {
		ords, err := s.needOrders()
		if err != nil {
			return repo.UserListQuery{}, err
		}
		ids, exclude, err := ords.UserIDsByPaid(ctx, f.PaidMin, f.PaidMax)
		if err != nil {
			return repo.UserListQuery{}, err
		}
		q.Sets = append(q.Sets, repo.IDSet{IDs: ids, Exclude: exclude})
	}
	return q, nil
}

// checkTraffic 校验流量条件，不合规的往 fields 记原因。
func checkTraffic(f UserFilter, fields map[string]string) {
	for _, b := range []struct {
		key string
		v   *int64
	}{{"traffic_used_min", f.TrafficUsedMin}, {"traffic_used_max", f.TrafficUsedMax}} {
		switch {
		case b.v == nil:
		case *b.v < 0:
			fields[b.key] = "已用流量不会是负数"
		case *b.v > filterTrafficMax:
			fields[b.key] = "数值太大"
		}
	}
	if f.TrafficUsedMin != nil && f.TrafficUsedMax != nil && *f.TrafficUsedMin > *f.TrafficUsedMax {
		fields["traffic_used_max"] = "上限不能小于下限"
	}
	if f.TrafficPctMin != nil && (*f.TrafficPctMin < 1 || *f.TrafficPctMin > filterPctMax) {
		fields["traffic_pct_min"] = "已用比例只能是 1–1000"
	}
}

// cleanFilterText 去空白并校验一段筛选文字（不含控制字符、不超长）；不合规时往 fields 记原因。
func cleanFilterText(raw, key string, fields map[string]string) (string, bool) {
	text, ok := cleanText(raw)
	if !ok {
		fields[key] = "内容格式不正确"
		return "", false
	}
	if utf8.RuneCountInString(text) > filterTextMax {
		fields[key] = "最多 200 字"
		return "", false
	}
	return text, true
}

// subTokenMinLen 与 subscription 的 minTokenLen 同值：更短的不可能是令牌，不去查。
const subTokenMinLen = 16

// maybeSubToken 判断搜索词可能是订阅令牌或订阅链接（不含 @ 与空白、够长、不是 UUID），
// 是的才去 subscription 反查。审计摘要不用它判，按令牌形片段隐去（redactTokens）。
func maybeSubToken(q string) bool {
	if len(q) < subTokenMinLen || strings.ContainsAny(q, "@ \t") {
		return false
	}
	_, err := uuid.Parse(q)
	return err != nil
}

// validDomain 判断是不是只含小写字母、数字、点、短横线的域名片段。
func validDomain(d string) bool {
	if len(d) > filterDomainMax {
		return false
	}
	for i := 0; i < len(d); i++ {
		ch := d[i]
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '.' && ch != '-' {
			return false
		}
	}
	return true
}

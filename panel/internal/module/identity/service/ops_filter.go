package service

import (
	"context"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// 批量运营（预览、导出、群发收件人、批量封禁）与后台用户列表用同一个 UserFilter、同一份校验（userListQuery）
// 和同一个 repo 查询，列表里圈出的人就是批量操作的那一批。批量运营只多两条自己的规矩：
// 状态只收 active / suspended / banned，不给状态时也一律不圈已注销账号（占位邮箱不可投递）。

// subIDs 按订阅条件取用户 id 集合与排除标志。
func (s *Service) subIDs(ctx context.Context, sf SubFilter) (filter bool, ids []uuid.UUID, exclude bool, err error) {
	if sf.Empty() {
		return false, nil, false, nil
	}
	op, err := s.needSubs()
	if err != nil {
		return false, nil, false, err
	}
	ids, exclude, err = op.UserIDsBySubFilter(ctx, sf)
	if err != nil {
		return false, nil, false, err
	}
	return true, ids, exclude, nil
}

// bulkQuery 校验批量运营的筛选并拼成 repo 查询条件。
func (s *Service) bulkQuery(ctx context.Context, f UserFilter) (repo.UserListQuery, error) {
	for _, st := range f.Statuses {
		if st != StatusActive && st != StatusSuspended && st != StatusBanned {
			return repo.UserListQuery{}, errs.Invalid(map[string]string{"status": "批量运营的状态只能是 active、suspended 或 banned"})
		}
	}
	if len(f.Statuses) == 0 {
		f.Statuses = liveStatuses()
	}
	return s.userListQuery(ctx, f)
}

// redactedQuery 是审计摘要里代替疑似订阅令牌的搜索词。
const redactedQuery = "[可能是订阅令牌，已隐去]"

// userFilterDigest 是审计用的圈人条件摘要：只列设了的条件，文字去掉首尾空白；空表示没有任何条件。
func userFilterDigest(f UserFilter) map[string]any {
	d := map[string]any{}
	text := func(key, v string) {
		if v = strings.TrimSpace(v); v != "" {
			d[key] = v
		}
	}
	flag := func(key string, v *bool) {
		if v != nil {
			d[key] = *v
		}
	}
	when := func(key string, v *time.Time) {
		if v != nil {
			d[key] = v.UTC().Format(time.RFC3339)
		}
	}
	// 搜索词可能是订阅令牌或链接时不记原文（令牌是凭据，审计里只记它被隐去了）
	if q := strings.TrimSpace(f.Query); maybeSubToken(q) {
		d["q"] = redactedQuery
	} else {
		text("q", q)
	}
	if len(f.Statuses) > 0 {
		d["status"] = f.Statuses
	}
	if f.GroupID != nil {
		d["group_id"] = f.GroupID.String()
	}
	if f.NoGroup {
		d["group_id"] = "none"
	}
	text("sub_state", f.SubState)
	flag("email_verified", f.EmailVerified)
	text("email_domain", f.EmailDomain)
	when("created_from", f.CreatedFrom)
	when("created_to", f.CreatedTo)
	when("last_login_from", f.LastLoginFrom)
	when("last_login_to", f.LastLoginTo)
	flag("never_logged_in", f.NeverLoggedIn)
	flag("has_referrer", f.HasReferrer)
	text("referrer", f.Referrer)
	if f.InviteesMin > 0 {
		d["invitees_min"] = f.InviteesMin
	}
	flag("has_note", f.HasNote)
	text("note", f.Note)
	if f.PlanID != nil {
		d["plan_id"] = f.PlanID.String()
	}
	when("expire_from", f.ExpireFrom)
	when("expire_to", f.ExpireTo)
	flag("trial", f.Trial)
	if f.BalanceMin != nil {
		d["balance_min"] = f.BalanceMin.StringFixed(2)
	}
	if f.BalanceMax != nil {
		d["balance_max"] = f.BalanceMax.StringFixed(2)
	}
	if f.TrafficUsedMin != nil {
		d["traffic_used_min"] = *f.TrafficUsedMin
	}
	if f.TrafficUsedMax != nil {
		d["traffic_used_max"] = *f.TrafficUsedMax
	}
	if f.TrafficPctMin != nil {
		d["traffic_pct_min"] = *f.TrafficPctMin
	}
	if f.PaidMin != nil {
		d["paid_min"] = f.PaidMin.StringFixed(2)
	}
	if f.PaidMax != nil {
		d["paid_max"] = f.PaidMax.StringFixed(2)
	}
	return d
}

// UserFilterDigest 是审计用的圈人条件摘要（供 notify 群发审计）。
func UserFilterDigest(f UserFilter) map[string]any {
	return userFilterDigest(f)
}

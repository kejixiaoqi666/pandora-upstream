package service

import (
	"context"
	"regexp"
	"strconv"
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

// redactedMark 是审计摘要里代替搜索词中令牌形片段的占位。
const redactedMark = "[疑似令牌已隐去]"

// tokenRun 是搜索词里的令牌形片段：令牌字符（base64url 与十六进制都落在这里）连续不短于 subTokenMinLen 个。
var tokenRun = regexp.MustCompile(`[A-Za-z0-9_-]{16,}`)

// queryWord 是搜索词里按空白分开的一个词。
var queryWord = regexp.MustCompile(`\S+`)

// pctEscape 是一个百分号编码的字节。
var pctEscape = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// redactTokens 把搜索词里的令牌形片段换成 redactedMark，其余文字原样保留，审计里看得出当时按什么圈的人。
// 带百分号编码的词（编码会把令牌字符切成短段）先解到底再判，解出令牌形片段就整词隐去。
// 放过两种：邮箱形的整词（只有一个 @、不含链接里才有的 / ? = & # :，本地部分再长也是在按邮箱找人），
// 带连字符的 36 位标准 UUID（用户 id）；32 位不带连字符的十六进制 uuid.Parse 也认，但它和 Xboard 迁入的令牌同形，一律隐去。
func redactTokens(q string) string {
	return queryWord.ReplaceAllStringFunc(q, func(w string) string {
		if d := pctDecodeAll(w); d != w && tokenRun.ReplaceAllStringFunc(d, redactRun) != d {
			return redactedMark
		}
		if strings.Count(w, "@") == 1 && !strings.ContainsAny(w, "/?=&#:") {
			return w
		}
		return tokenRun.ReplaceAllStringFunc(w, redactRun)
	})
}

// redactRun 隐去一段令牌形片段，标准 UUID 除外。
func redactRun(s string) string {
	if len(s) == 36 {
		if _, err := uuid.Parse(s); err == nil {
			return s
		}
	}
	return redactedMark
}

// pctDecodeAll 反复解开合法的 %XX 直到不再变化（多层编码也解到底），不合法的 % 原样留着。
// 每解一层都变短，循环次数不超过词长。
func pctDecodeAll(s string) string {
	for {
		d := pctEscape.ReplaceAllStringFunc(s, func(e string) string {
			b, _ := strconv.ParseUint(e[1:], 16, 8)
			return string([]byte{byte(b)})
		})
		if d == s {
			return s
		}
		s = d
	}
}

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
	// 令牌是凭据：搜索词里的令牌形片段不记原文（不论搜索词整体是不是令牌或链接）
	text("q", redactTokens(f.Query))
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

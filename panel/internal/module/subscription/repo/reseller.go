package repo

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

// 分销中心列表的状态筛选（与 service 的 State 口径一致，待激活单独一类）。
const (
	ResellerStatePending = "pending"
	ResellerStateLive    = "live"
	ResellerStateExpired = "expired"
	ResellerStateEnded   = "ended"
	// ResellerStatePaused 是订阅链接暂停中的（没停用的）；与上面几类不互斥
	ResellerStatePaused = "paused"
)

// ResellerFilter 是分销中心列表的筛选。Q 按备注包含匹配（不分大小写）；TokenHash 非空时，当前有效链接是这个令牌的那一份也算命中（与 Q 是「或」）；State 为空不筛。
type ResellerFilter struct {
	Kind, Plan, Expiry string
	Q                  string
	TokenHash          []byte
	State              string
	// NoAccount 只要还没挂靠客户账号的；Shared 只要近 7 天成功拉取来源超过 ResellerSharedSources 个的（疑似分享）
	NoAccount bool
	Shared    bool
	// Sort 排序：空或 "new" 新开的在前；"expire" 快到期的在前（待激活、永久排最后）；"traffic" 本期用量多的在前
	Sort   string
	Limit  int
	Offset int
}

// ResellerSharedSources 是「疑似分享」的门槛：近 7 天不同来源数超过它。与详情里的近 7 天来源同一口径（成功、非运维拉取、按 ip_hash 去重）。
const ResellerSharedSources = 5

// ResellerRow 是分销中心列表的一行：订阅、当前有效凭据（密文）、本期流量窗口里最紧的一行。
type ResellerRow struct {
	ID                uuid.UUID  `gorm:"column:id"`
	Label             *string    `gorm:"column:label"`
	PlanID            uuid.UUID  `gorm:"column:plan_id"`
	Status            string     `gorm:"column:status"`
	PeriodEnd         time.Time  `gorm:"column:period_end"`
	Permanent         bool       `gorm:"column:permanent"`
	RenewalClosedAt   *time.Time `gorm:"column:renewal_closed_at"`
	ActivationPending bool       `gorm:"column:activation_pending"`
	PausedBy          *string    `gorm:"column:paused_by"`
	CreatedAt         time.Time  `gorm:"column:created_at"`
	TokenEncrypted    []byte     `gorm:"column:token_encrypted"`
	LastFetchedAt     *time.Time `gorm:"column:last_fetched_at"`
	TrafficLimit      *int64     `gorm:"column:traffic_limit"`
	TrafficBonus      *int64     `gorm:"column:traffic_bonus"`
	TrafficUsed       *int64     `gorm:"column:traffic_used"`
	// AccountUserID、AccountEmail 是挂靠账号（00213）；还没建账号为 nil
	AccountUserID *uuid.UUID `gorm:"column:account_user_id"`
	AccountEmail  *string    `gorm:"column:account_email"`
	Total         int        `gorm:"column:total"`
}

// resellerStateCond 是状态筛选的 SQL 条件（参数都是 now）。
func resellerStateCond(state string) (string, int) {
	switch state {
	case ResellerStatePending:
		return ` AND s.activation_pending`, 0
	case ResellerStateLive:
		return ` AND s.status = 'active' AND NOT s.activation_pending AND s.current_period_end > ?`, 1
	case ResellerStateExpired:
		return ` AND s.renewal_closed_at IS NULL AND NOT s.activation_pending AND (s.status = 'expired' OR s.current_period_end <= ?)`, 1
	case ResellerStateEnded:
		return ` AND s.renewal_closed_at IS NOT NULL`, 0
	case ResellerStatePaused:
		return ` AND s.paused_at IS NOT NULL AND s.renewal_closed_at IS NULL`, 0
	}
	return "", 0
}

// ResellerSubscriptions 列 owner 名下的分销订阅（新开的在前），带当前有效凭据与本期流量。
// 先在 subscriptions 上按 subscriptions_reseller_user_idx 取一页 id（总数在同一步用窗口函数数），再只对这一页连凭据与配额（LATERAL）。
func (r *Repo) ResellerSubscriptions(ctx context.Context, owner uuid.UUID, f ResellerFilter, now time.Time) ([]ResellerRow, error) {
	// 参数按 SQL 里出现的顺序：属主 → 状态条件里的 now → 备注模式 → 令牌哈希
	cond, nowArgs := resellerStateCond(f.State)
	args := []any{owner}
	for range nowArgs {
		args = append(args, now)
	}
	switch f.Kind {
	case "one_time":
		cond += " AND s.snapshot_interval='one_time'"
	case "subscription":
		cond += " AND s.snapshot_interval<>'one_time'"
	}
	if f.Plan != "" {
		cond += " AND s.plan_id=?"
		args = append(args, f.Plan)
	}
	switch f.Expiry {
	case "3", "7", "30":
		days := map[string]int{"3": 3, "7": 7, "30": 30}[f.Expiry]
		cond += " AND NOT s.permanent AND NOT s.activation_pending AND s.renewal_closed_at IS NULL AND s.status='active' AND s.current_period_end>? AND s.current_period_end<=?"
		args = append(args, now, now.AddDate(0, 0, days))
	case "permanent":
		cond += " AND s.permanent AND NOT s.activation_pending AND s.renewal_closed_at IS NULL"
	}
	if f.Q != "" {
		// 备注或挂靠账号邮箱包含搜索词
		pat := db.ContainsPattern(f.Q)
		match := `s.label ILIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM users au WHERE au.id = s.account_user_id AND au.email ILIKE ? ESCAPE '\')`
		args = append(args, pat, pat)
		if pred, arg := resellerIDMatch(f.Q); pred != "" {
			match += " OR " + pred
			args = append(args, arg)
		}
		if len(f.TokenHash) > 0 {
			// 走 token_hash 唯一索引
			match += ` OR EXISTS (SELECT 1 FROM subscription_credentials c
			            WHERE c.token_hash = ? AND c.subscription_id = s.id AND c.status = 'active')`
			args = append(args, f.TokenHash)
		}
		cond += ` AND (` + match + `)`
	}
	if f.NoAccount {
		cond += " AND s.account_user_id IS NULL"
	}
	if f.Shared {
		cond += ` AND (SELECT count(DISTINCT f.ip_hash) FROM subscription_credentials c
		  JOIN subscription_fetch_log f ON f.credential_id = c.id AND f.result = 'ok' AND f.fetched_at > ? AND NOT f.ops
		 WHERE c.subscription_id = s.id) > ?`
		args = append(args, now.AddDate(0, 0, -7), ResellerSharedSources)
	}
	wNow, wGrace := trafficQuotaWindow(now)
	order := "s.created_at DESC, s.id DESC"
	switch f.Sort {
	case "expire":
		order = "(s.permanent OR s.activation_pending OR s.renewal_closed_at IS NOT NULL), s.current_period_end ASC, s.id DESC"
	case "traffic":
		// 本期窗口里用量最大的那一行；排序表达式只在行号里出现一次（在 WHERE 之前），参数放最前
		order = `(SELECT max(qb.consumed) FROM quota_balances qb WHERE qb.subscription_id = s.id AND ` + trafficQuotaWindowCond + `) DESC NULLS LAST, s.created_at DESC, s.id DESC`
	}
	if f.Sort == "traffic" {
		args = append([]any{wNow, wGrace}, args...)
	}
	args = append(args, f.Limit, f.Offset, wNow, wGrace)
	var out []ResellerRow
	err := r.d.Conn(ctx).Raw(`
		WITH page AS (
		  SELECT s.id, s.label, s.plan_id, s.status, s.current_period_end AS period_end, s.permanent, s.renewal_closed_at,
		         s.activation_pending, s.paused_by, s.created_at, s.account_user_id, count(*) OVER () AS total,
		         row_number() OVER (ORDER BY `+order+`) AS ord
		    FROM subscriptions s
		   WHERE s.user_id = ? AND s.reseller AND NOT s.gift_card`+cond+`
		   ORDER BY ord
		   LIMIT ? OFFSET ?)
		SELECT p.*, au.email AS account_email, sc.token_encrypted, sc.last_fetched_at,
		       q.limit_value AS traffic_limit, q.bonus_value AS traffic_bonus, q.consumed AS traffic_used
		  FROM page p
		  LEFT JOIN users au ON au.id = p.account_user_id
		  LEFT JOIN subscription_credentials sc ON sc.subscription_id = p.id AND sc.status = 'active'
		  LEFT JOIN LATERAL (
			SELECT qb.limit_value, qb.bonus_value, qb.consumed
			  FROM quota_balances qb
			 WHERE qb.subscription_id = p.id AND `+trafficQuotaWindowCond+`
			 ORDER BY (qb.limit_value IS NULL), (qb.limit_value + qb.bonus_value - qb.consumed), qb.period_end DESC NULLS LAST
			 LIMIT 1
		  ) q ON true
		 ORDER BY p.ord`, args...).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []ResellerRow{}, nil
	}
	return out, nil
}

// ResellerTokenOwners 按令牌哈希找 owner 名下分销订阅当前有效的那一份：哈希 → 订阅 id（找不到的不在结果里）。
// 分销中心「按链接续费」用。走 subscription_credentials 的 token_hash 唯一索引。
func (r *Repo) ResellerTokenOwners(ctx context.Context, owner uuid.UUID, hashes [][]byte) (map[string]uuid.UUID, error) {
	out := map[string]uuid.UUID{}
	if len(hashes) == 0 {
		return out, nil
	}
	var rows []struct {
		TokenHash      []byte    `gorm:"column:token_hash"`
		SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT sc.token_hash, sc.subscription_id
		  FROM subscription_credentials sc
		  JOIN subscriptions s ON s.id = sc.subscription_id
		 WHERE sc.token_hash IN ? AND sc.status = 'active' AND s.user_id = ? AND s.reseller AND NOT s.gift_card`, hashes, owner).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	for _, row := range rows {
		out[string(row.TokenHash)] = row.SubscriptionID
	}
	return out, nil
}

// ResellerCounts 数 owner 名下分销订阅各状态的份数（一条 SQL，走 subscriptions_reseller_user_idx）。
type ResellerCounts struct {
	Pending int `gorm:"column:pending"`
	Live    int `gorm:"column:live"`
	Expired int `gorm:"column:expired"`
	Ended   int `gorm:"column:ended"`
	// Unlinked 是还没建挂靠账号的份数（不数已停用的）
	Unlinked int `gorm:"column:unlinked"`
}

// ResellerCountsByOwner 见 ResellerCounts。
func (r *Repo) ResellerCountsByOwner(ctx context.Context, owner uuid.UUID, now time.Time) (ResellerCounts, error) {
	var c ResellerCounts
	err := r.d.Conn(ctx).Raw(`
		SELECT count(*) FILTER (WHERE activation_pending) AS pending,
		       count(*) FILTER (WHERE status = 'active' AND NOT activation_pending AND current_period_end > ?) AS live,
		       count(*) FILTER (WHERE renewal_closed_at IS NULL AND NOT activation_pending AND (status = 'expired' OR current_period_end <= ?)) AS expired,
		       count(*) FILTER (WHERE renewal_closed_at IS NOT NULL) AS ended,
		       count(*) FILTER (WHERE account_user_id IS NULL AND renewal_closed_at IS NULL) AS unlinked
		  FROM subscriptions WHERE user_id = ? AND reseller AND NOT gift_card`, now, now, owner).Scan(&c).Error
	return c, mapErr(err)
}

var subTail = regexp.MustCompile("^[0-9a-fA-F]{8}$")

func resellerIDMatch(q string) (string, any) {
	if len(q) == 36 {
		if id, e := uuid.Parse(q); e == nil {
			return "s.id=?", id
		}
	}
	if subTail.MatchString(q) {
		return "right(s.id::text,8)=?", strings.ToLower(q)
	}
	return "", nil
}

type ResellerMatch struct {
	ID, UserID, PlanID uuid.UUID
	Label              string
}

func (r *Repo) FindResellerIDs(ctx context.Context, q string) ([]ResellerMatch, error) {
	pred, arg := resellerIDMatch(q)
	out := []ResellerMatch{}
	if pred == "" {
		return out, nil
	}
	err := r.d.Conn(ctx).Raw("SELECT s.id,s.user_id,s.plan_id,s.label FROM subscriptions s WHERE s.reseller AND "+pred+" ORDER BY s.id", arg).Scan(&out).Error
	return out, err
}

// ResellerUnlinked 取 owner 名下还没挂靠账号、也没停用的分销订阅 id（先开的在前），最多 limit 份；
// only 非空时只在这几份里找。
func (r *Repo) ResellerUnlinked(ctx context.Context, owner uuid.UUID, only []uuid.UUID, limit int) ([]uuid.UUID, error) {
	q := `SELECT id FROM subscriptions WHERE user_id = ? AND reseller AND NOT gift_card AND account_user_id IS NULL AND renewal_closed_at IS NULL`
	args := []any{owner}
	if len(only) > 0 {
		q += ` AND id IN ?`
		args = append(args, only)
	}
	q += ` ORDER BY created_at, id LIMIT ?`
	args = append(args, limit)
	out := []uuid.UUID{}
	err := r.d.Conn(ctx).Raw(q, args...).Scan(&out).Error
	return out, mapErr(err)
}

// LinkResellerAccount 给 owner 名下一份还没挂靠的分销订阅挂上账号；已挂过或不是他的回 false。
func (r *Repo) LinkResellerAccount(ctx context.Context, owner, subID, accountID uuid.UUID) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE subscriptions SET account_user_id = ?, updated_at = now()
		 WHERE id = ? AND user_id = ? AND reseller AND NOT gift_card AND account_user_id IS NULL`, accountID, subID, owner)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// LinkedOf 找挂靠账号 accountID 挂着的那一份分销订阅：订阅 id 与属主（分销商）；没有回 ok=false。
func (r *Repo) LinkedOf(ctx context.Context, accountID uuid.UUID) (id, owner uuid.UUID, ok bool, err error) {
	var row struct {
		ID     uuid.UUID `gorm:"column:id"`
		UserID uuid.UUID `gorm:"column:user_id"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT id, user_id FROM subscriptions WHERE account_user_id = ? AND reseller`, accountID).Scan(&row).Error; err != nil {
		return uuid.Nil, uuid.Nil, false, mapErr(err)
	}
	return row.ID, row.UserID, row.ID != uuid.Nil, nil
}

// ResellerAccountOf 取 owner 名下一份分销订阅挂着的账号；不是他的、没挂回 ok=false。
func (r *Repo) ResellerAccountOf(ctx context.Context, owner, subID uuid.UUID) (uuid.UUID, bool, error) {
	// 扫进带列名的结构体：直接 Scan 进 *uuid.UUID 时 GORM 把它当成 16 个 uint8 的数组，拿到文本 uuid 就报错
	var row struct {
		AccountUserID *uuid.UUID `gorm:"column:account_user_id"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT account_user_id FROM subscriptions WHERE id = ? AND user_id = ? AND reseller AND NOT gift_card`, subID, owner).Scan(&row).Error; err != nil {
		return uuid.Nil, false, mapErr(err)
	}
	if row.AccountUserID == nil {
		return uuid.Nil, false, nil
	}
	return *row.AccountUserID, true, nil
}

// ResellerExpiredRow 是到期满宽限期、挂靠账号还没注销的一份分销订阅。
type ResellerExpiredRow struct {
	ID              uuid.UUID  `gorm:"column:id"`
	Owner           uuid.UUID  `gorm:"column:user_id"`
	AccountUserID   uuid.UUID  `gorm:"column:account_user_id"`
	AccountEmail    string     `gorm:"column:account_email"`
	PeriodEnd       time.Time  `gorm:"column:period_end"`
	RenewalClosedAt *time.Time `gorm:"column:renewal_closed_at"`
}

// ResellerExpiredAccounts 取到期早于 before、挂靠账号还没注销的分销订阅（永久的、待激活的不算；销毁过的按销毁时截到的期末算），先到期的在前，最多 limit 份。
// after 非空时从它之后接着取（按到期时间、id 排序翻页）：排在前面一直注销不掉的（账号有余额、佣金）不会挡住后面的。
func (r *Repo) ResellerExpiredAccounts(ctx context.Context, before time.Time, after *ResellerExpiredRow, limit int) ([]ResellerExpiredRow, error) {
	out := []ResellerExpiredRow{}
	q := `
		SELECT s.id, s.user_id, s.account_user_id, u.email AS account_email, s.current_period_end AS period_end, s.renewal_closed_at
		  FROM subscriptions s
		  JOIN users u ON u.id = s.account_user_id AND u.status <> 'deleted'
		 WHERE s.reseller AND NOT s.gift_card AND NOT s.permanent AND NOT s.activation_pending AND s.current_period_end < ?`
	args := []any{before}
	if after != nil {
		q += ` AND (s.current_period_end, s.id) > (?, ?)`
		args = append(args, after.PeriodEnd, after.ID)
	}
	q += `
		 ORDER BY s.current_period_end, s.id
		 LIMIT ?`
	args = append(args, limit)
	err := r.d.Conn(ctx).Raw(q, args...).Scan(&out).Error
	return out, mapErr(err)
}

// ResellerFetchRow 是一份分销订阅的一次拉取（IP、UA 是密文）。
type ResellerFetchRow struct {
	FetchedAt time.Time `gorm:"column:fetched_at"`
	IPEnc     []byte    `gorm:"column:ip_enc"`
	UAEnc     []byte    `gorm:"column:ua_enc"`
	UAFamily  string    `gorm:"column:ua_family"`
	Result    string    `gorm:"column:result"`
}

// ResellerFetches 取 owner 名下一份分销订阅最近 limit 次拉取（不含我们自己的运维拉取），外加 since 以来成功拉取的不同来源数。
// 拉取日志没有按订阅的索引：经这份订阅的各条凭据走 subscription_fetch_log_cred_idx。
func (r *Repo) ResellerFetches(ctx context.Context, owner, subID uuid.UUID, limit int, since time.Time) ([]ResellerFetchRow, int, error) {
	out := []ResellerFetchRow{}
	err := r.d.Conn(ctx).Raw(`
		SELECT f.fetched_at, f.ip_enc, f.ua_enc, f.ua_family, f.result
		  FROM subscription_credentials c
		  JOIN subscriptions s ON s.id = c.subscription_id AND s.user_id = ? AND s.reseller AND NOT s.gift_card
		  JOIN subscription_fetch_log f ON f.credential_id = c.id AND NOT f.ops
		 WHERE c.subscription_id = ?
		 ORDER BY f.fetched_at DESC, f.id DESC LIMIT ?`, owner, subID, limit).Scan(&out).Error
	if err != nil {
		return nil, 0, mapErr(err)
	}
	// 来源数同样只认 owner 名下的分销订阅：不靠调用方先查过归属
	var n int
	err = r.d.Conn(ctx).Raw(`
		SELECT count(DISTINCT f.ip_hash)::int
		  FROM subscription_credentials c
		  JOIN subscriptions s ON s.id = c.subscription_id AND s.user_id = ? AND s.reseller AND NOT s.gift_card
		  JOIN subscription_fetch_log f ON f.credential_id = c.id AND f.result = 'ok' AND f.fetched_at > ? AND NOT f.ops
		 WHERE c.subscription_id = ?`, owner, since, subID).Scan(&n).Error
	return out, n, mapErr(err)
}

package repo

// 后台「IP 情报」页的读数：封禁规则（node_defense_rules）按来源前缀聚合，配合小时汇总（node_defense_hourly）看来源做了什么。
// 全是只读；不新增表。规则表永久保留，小时汇总保留一年，页面只看最近一段。

import (
	"context"
	"time"
)

// IPIntelRuleRow 是一条封禁规则（趋势、原因、时长分布按它在 Go 里算）。
type IPIntelRuleRow struct {
	ID          int64      `gorm:"column:id"`
	Prefix      string     `gorm:"column:prefix"`
	Level       int16      `gorm:"column:level"`
	Origin      string     `gorm:"column:origin"`
	Status      string     `gorm:"column:status"`
	Strikes     int32      `gorm:"column:strikes"`
	TTLSeconds  int32      `gorm:"column:ttl_seconds"`
	Evidence    string     `gorm:"column:evidence"`
	CreatedAt   time.Time  `gorm:"column:created_at"`
	ActivatedAt *time.Time `gorm:"column:activated_at"`
	ExpiresAt   time.Time  `gorm:"column:expires_at"`
	RevokedAt   *time.Time `gorm:"column:revoked_at"`
}

// IPIntelRules 读 since 之后创建的规则，加上此刻仍在途（待确认、生效）的规则，最近的在前，最多 limit 条。
func (r *Repo) IPIntelRules(ctx context.Context, since time.Time, limit int) ([]IPIntelRuleRow, error) {
	var out []IPIntelRuleRow
	err := r.d.Conn(ctx).Raw(`
		SELECT id, prefix::text AS prefix, level, origin, status, strikes, ttl_seconds, evidence::text AS evidence,
		       created_at, activated_at, expires_at, revoked_at
		  FROM node_defense_rules
		 WHERE created_at >= ? OR status IN ('pending', 'active')
		 ORDER BY created_at DESC, id DESC
		 LIMIT ?`, since, limit).Scan(&out).Error
	return out, err
}

// IPIntelCounts 是关键数里要精确计数的几项（不受上面 limit 影响）。
type IPIntelCounts struct {
	Active         int64 `gorm:"column:active"`          // 此刻生效（状态 active 且没到期）
	Pending        int64 `gorm:"column:pending"`         // 待人工确认
	LongestSeconds int64 `gorm:"column:longest_seconds"` // 生效中的规则里已经封了最久的那条（从生效算起）
	Repeat         int64 `gorm:"column:repeat_sources"`  // 窗口内同一前缀被封两次以上（或单条规则记着重犯）的来源数
	NewSince       int64 `gorm:"column:new_since"`       // todayStart 之后新建的规则数
	NewPrev        int64 `gorm:"column:new_prev"`        // 前一天新建的规则数
}

// IPIntelCountsAt 读关键数。now 是此刻，since 是「重复被封」的回看起点，todayStart 是今天零点（调用方按北京时间定）。
func (r *Repo) IPIntelCountsAt(ctx context.Context, now, since, todayStart time.Time) (IPIntelCounts, error) {
	var out []IPIntelCounts
	err := r.d.Conn(ctx).Raw(`
		SELECT (SELECT count(*) FROM node_defense_rules WHERE status = 'active' AND expires_at > ?::timestamptz)::bigint AS active,
		       (SELECT count(*) FROM node_defense_rules WHERE status = 'pending' AND expires_at > ?::timestamptz)::bigint AS pending,
		       coalesce((SELECT max(extract(epoch FROM (?::timestamptz - activated_at))) FROM node_defense_rules
		                  WHERE status = 'active' AND expires_at > ?::timestamptz), 0)::bigint AS longest_seconds,
		       (SELECT count(*) FROM (SELECT prefix FROM node_defense_rules WHERE created_at >= ?::timestamptz
		                               GROUP BY prefix HAVING count(*) >= 2 OR max(strikes) >= 2) t)::bigint AS repeat_sources,
		       (SELECT count(*) FROM node_defense_rules WHERE created_at >= ?::timestamptz)::bigint AS new_since,
		       (SELECT count(*) FROM node_defense_rules WHERE created_at >= ?::timestamptz AND created_at < ?::timestamptz)::bigint AS new_prev`,
		now, now, now, now, since, todayStart, todayStart.Add(-24*time.Hour), todayStart).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return IPIntelCounts{}, err
	}
	return out[0], nil
}

// IPIntelRuleDrops 读各服务器最近一份上报里的规则丢弃：实际按面板规则丢了多少连接，以及 monitor 档位下「本来会丢」多少。
// 两个数都是节点自开机起的累计，不是窗口内的（小时汇总里的事件等级只到 L3，L4 的丢弃不在里面）。
func (r *Repo) IPIntelRuleDrops(ctx context.Context) (drops, would int64, err error) {
	var out []struct {
		Drops int64 `gorm:"column:drops"`
		Would int64 `gorm:"column:would"`
	}
	err = r.d.Conn(ctx).Raw(`
		SELECT coalesce(sum(rule_drops), 0)::bigint AS drops, coalesce(sum(would_rule_drop), 0)::bigint AS would
		  FROM node_defense_status`).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return 0, 0, err
	}
	return out[0].Drops, out[0].Would, nil
}

// IPIntelPolicy 读国内机房策略的模式与当前规则包里策略展开的条数（只读两个数，不取规则包内容）。
func (r *Repo) IPIntelPolicy(ctx context.Context) (mode string, prefixes int64, err error) {
	var out []struct {
		Mode     string `gorm:"column:mode"`
		Prefixes int64  `gorm:"column:prefixes"`
	}
	err = r.d.Conn(ctx).Raw(`
		SELECT coalesce((SELECT mode FROM node_defense_policies WHERE key = 'cn_datacenter'), 'off') AS mode,
		       coalesce((SELECT policy_count FROM node_defense_bundle LIMIT 1), 0)::bigint AS prefixes`).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return "off", 0, err
	}
	return out[0].Mode, out[0].Prefixes, nil
}

// IPIntelSourceRow 是一个来源前缀的封禁档案（把它所有规则合在一起）。
type IPIntelSourceRow struct {
	Prefix       string     `gorm:"column:prefix"`
	Bans         int64      `gorm:"column:bans"`
	MaxStrikes   int32      `gorm:"column:max_strikes"`
	FirstBan     time.Time  `gorm:"column:first_ban"`
	LastBan      time.Time  `gorm:"column:last_ban"`
	SetSeconds   int64      `gorm:"column:set_secs"` // 规则设定时长之和（只算生效过的）
	EffSeconds   int64      `gorm:"column:eff_secs"` // 实际在封时长之和（到撤销、到期或此刻为止）
	Live         bool       `gorm:"column:live"`
	Pending      bool       `gorm:"column:pending"`
	LiveUntil    *time.Time `gorm:"column:live_until"`
	LastStatus   string     `gorm:"column:last_status"`
	LastOrigin   string     `gorm:"column:last_origin"`
	LastEvidence string     `gorm:"column:last_evidence"`
	LastRevoked  *time.Time `gorm:"column:last_revoked"`
}

// IPIntelSources 按前缀合并规则，最近被封的在前，最多 limit 个前缀；窗口外创建但仍在途的前缀照样收。
func (r *Repo) IPIntelSources(ctx context.Context, now, since time.Time, limit int) ([]IPIntelSourceRow, error) {
	var out []IPIntelSourceRow
	err := r.d.Conn(ctx).Raw(`
		SELECT prefix::text AS prefix,
		       count(*)::bigint AS bans,
		       max(strikes)::int AS max_strikes,
		       min(created_at) AS first_ban,
		       max(created_at) AS last_ban,
		       coalesce(sum(ttl_seconds) FILTER (WHERE activated_at IS NOT NULL), 0)::bigint AS set_secs,
		       coalesce(sum(greatest(0, extract(epoch FROM (least(coalesce(revoked_at, expires_at), expires_at, ?::timestamptz) - activated_at))))
		                FILTER (WHERE activated_at IS NOT NULL), 0)::bigint AS eff_secs,
		       coalesce(bool_or(status = 'active' AND expires_at > ?::timestamptz), false) AS live,
		       coalesce(bool_or(status = 'pending' AND expires_at > ?::timestamptz), false) AS pending,
		       max(expires_at) FILTER (WHERE status = 'active' AND expires_at > ?::timestamptz) AS live_until,
		       (array_agg(status ORDER BY created_at DESC, id DESC))[1] AS last_status,
		       (array_agg(origin ORDER BY created_at DESC, id DESC))[1] AS last_origin,
		       (array_agg(evidence::text ORDER BY created_at DESC, id DESC))[1] AS last_evidence,
		       (array_agg(revoked_at ORDER BY created_at DESC, id DESC))[1] AS last_revoked
		  FROM node_defense_rules
		 WHERE created_at >= ?::timestamptz OR status IN ('pending', 'active')
		 GROUP BY prefix
		 ORDER BY max(created_at) DESC, prefix
		 LIMIT ?`, now, now, now, now, since, limit).Scan(&out).Error
	return out, err
}

// hourlyWithin 取落在前缀 p.prefix 里、hour_start 不早于 ? 的小时汇总行（列：scenario、event_count、hour_start、server_id）。
// 单写 `source <<= prefix` 用不上 (source, hour_start) 索引，会把小时汇总全扫一遍再逐个前缀过滤；
// 先用 source 的地址范围走索引，再用 <<= 精确过滤（线上 152 个前缀实测 4.2 s → 80 ms，合计事件数一致）。
const hourlyRange = `
		 h.source >= set_masklen(network(p.prefix)::inet, CASE WHEN family(p.prefix) = 4 THEN 32 ELSE 128 END)
		   AND h.source <= set_masklen(broadcast(p.prefix::inet), CASE WHEN family(p.prefix) = 4 THEN 32 ELSE 128 END)
		   AND h.source <<= p.prefix AND h.hour_start >= ?`

const hourlyWithin = `
		SELECT h.scenario, h.event_count, h.hour_start, h.server_id FROM node_defense_hourly h
		 WHERE` + hourlyRange

// IPIntelTopRow 是排行里的一个前缀与它的排序值（被封次数，或事件数）。
type IPIntelTopRow struct {
	Prefix string `gorm:"column:prefix"`
	N      int64  `gorm:"column:n"`
}

// IPIntelTopBans 取 since 之后被封次数最多的前缀（同次数最近被封的在前），最多 limit 个。
func (r *Repo) IPIntelTopBans(ctx context.Context, since time.Time, limit int) ([]IPIntelTopRow, error) {
	var out []IPIntelTopRow
	err := r.d.Conn(ctx).Raw(`
		SELECT prefix::text AS prefix, count(*)::bigint AS n
		  FROM node_defense_rules WHERE created_at >= ?
		 GROUP BY prefix ORDER BY n DESC, max(created_at) DESC, prefix LIMIT ?`, since, limit).Scan(&out).Error
	return out, err
}

// IPIntelTopEvents 取 since 之后事件数最多的单个来源（不含已认证与基础设施来源），最多 limit 个；前缀写成 /32 或 /128。
func (r *Repo) IPIntelTopEvents(ctx context.Context, since time.Time, limit int) ([]IPIntelTopRow, error) {
	var out []IPIntelTopRow
	err := r.d.Conn(ctx).Raw(`
		SELECT set_masklen(source, CASE WHEN family(source) = 4 THEN 32 ELSE 128 END)::cidr::text AS prefix, sum(event_count)::bigint AS n
		  FROM node_defense_hourly
		 WHERE hour_start >= ? AND NOT authenticated AND NOT infrastructure
		 GROUP BY source ORDER BY n DESC, source LIMIT ?`, since, limit).Scan(&out).Error
	return out, err
}

// IPIntelTopDetailRow 是排行里一个前缀的补充数：窗口内事件、被降级或拖延的事件、涉及服务器、最近出现，以及覆盖它的封禁。
type IPIntelTopDetailRow struct {
	Prefix    string     `gorm:"column:prefix"`
	Events    int64      `gorm:"column:events"`
	Throttled int64      `gorm:"column:throttled"`
	Servers   int64      `gorm:"column:servers"`
	LastSeen  *time.Time `gorm:"column:last_seen"`
	Bans      int64      `gorm:"column:bans"`
	Live      bool       `gorm:"column:live"`
}

// IPIntelTopDetail一次读完一批前缀（排行里至多二十个）的补充数。事件与被限速口径同 IPIntelTopEvents（不含已认证与基础设施来源）；
// 被封次数与「正被封」按封禁前缀覆盖该前缀算（含更宽的封禁）。
func (r *Repo) IPIntelTopDetail(ctx context.Context, prefixes []string, since, now time.Time) ([]IPIntelTopDetailRow, error) {
	if len(prefixes) == 0 {
		return nil, nil
	}
	arr := cidrArray(prefixes)
	var out []IPIntelTopDetailRow
	err := r.d.Conn(ctx).Raw(`
		SELECT p.prefix::text AS prefix,
		       coalesce(e.events, 0)::bigint AS events, coalesce(e.throttled, 0)::bigint AS throttled, coalesce(e.servers, 0)::bigint AS servers, e.last_seen,
		       coalesce(b.bans, 0)::bigint AS bans, coalesce(b.live, false) AS live
		  FROM unnest(?::cidr[]) AS p(prefix)
		  LEFT JOIN LATERAL (
		       SELECT sum(h.event_count) AS events,
		              sum(h.event_count) FILTER (WHERE h.max_level >= 2 AND NOT h.observe_only) AS throttled,
		              count(DISTINCT h.server_id) AS servers, max(h.hour_start) AS last_seen
		         FROM node_defense_hourly h
		        WHERE`+hourlyRange+` AND NOT h.authenticated AND NOT h.infrastructure) e ON true
		  LEFT JOIN LATERAL (
		       SELECT count(*) FILTER (WHERE r.created_at >= ?) AS bans, bool_or(r.status = 'active' AND r.expires_at > ?::timestamptz) AS live
		         FROM node_defense_rules r WHERE r.prefix >>= p.prefix) b ON true`, arr, since, since, now).Scan(&out).Error
	return out, err
}

// IPIntelActivityRow 是某个前缀下一个场景的事件数（来源落在前缀里的小时汇总行合计）。
type IPIntelActivityRow struct {
	Prefix   string `gorm:"column:prefix"`
	Scenario int    `gorm:"column:scenario"`
	Events   int64  `gorm:"column:events"`
}

// IPIntelActivity 读一批前缀自 since 起各场景的事件数。prefixes 是 cidr 文本；来源含在前缀里（<<=）就算。
func (r *Repo) IPIntelActivity(ctx context.Context, prefixes []string, since time.Time) ([]IPIntelActivityRow, error) {
	if len(prefixes) == 0 {
		return nil, nil
	}
	var out []IPIntelActivityRow
	err := r.d.Conn(ctx).Raw(`
		SELECT p.prefix::text AS prefix, h.scenario, sum(h.event_count)::bigint AS events
		  FROM unnest(?::cidr[]) AS p(prefix)
		  JOIN LATERAL (`+hourlyWithin+`) h ON true
		 GROUP BY p.prefix, h.scenario`, cidrArray(prefixes), since).Scan(&out).Error
	return out, err
}

// IPIntelPresenceRow 是某个前缀的最近出现、碰过几台服务器。
type IPIntelPresenceRow struct {
	Prefix   string    `gorm:"column:prefix"`
	LastSeen time.Time `gorm:"column:last_seen"`
	Servers  int64     `gorm:"column:servers"`
}

// IPIntelPresence 读一批前缀自 since 起的最近出现时间与涉及的服务器数。
func (r *Repo) IPIntelPresence(ctx context.Context, prefixes []string, since time.Time) ([]IPIntelPresenceRow, error) {
	if len(prefixes) == 0 {
		return nil, nil
	}
	var out []IPIntelPresenceRow
	err := r.d.Conn(ctx).Raw(`
		SELECT p.prefix::text AS prefix, max(h.hour_start) AS last_seen, count(DISTINCT h.server_id)::bigint AS servers
		  FROM unnest(?::cidr[]) AS p(prefix)
		  JOIN LATERAL (`+hourlyWithin+`) h ON true
		 GROUP BY p.prefix`, cidrArray(prefixes), since).Scan(&out).Error
	return out, err
}

// IPIntelDailyRow 是某个前缀一天的事件数（按北京时间分天）。
type IPIntelDailyRow struct {
	Prefix string `gorm:"column:prefix"`
	Day    string `gorm:"column:day"`
	Events int64  `gorm:"column:events"`
}

// IPIntelDaily 读一批前缀自 since 起每天的事件数，给档案表的近 30 天小柱图。
func (r *Repo) IPIntelDaily(ctx context.Context, prefixes []string, since time.Time) ([]IPIntelDailyRow, error) {
	if len(prefixes) == 0 {
		return nil, nil
	}
	var out []IPIntelDailyRow
	err := r.d.Conn(ctx).Raw(`
		SELECT p.prefix::text AS prefix, to_char((h.hour_start AT TIME ZONE 'Asia/Shanghai')::date, 'YYYY-MM-DD') AS day,
		       sum(h.event_count)::bigint AS events
		  FROM unnest(?::cidr[]) AS p(prefix)
		  JOIN LATERAL (`+hourlyWithin+`) h ON true
		 GROUP BY p.prefix, day`, cidrArray(prefixes), since).Scan(&out).Error
	return out, err
}

// cidrArray 把前缀文本列表写成 PostgreSQL 数组字面量；调用方传进来的都是库里读出来的 cidr 文本（只有数字、点、冒号、字母 a-f 与斜杠），
// 这里再过滤一遍，含其他字符的丢弃，所以字面量里不会有引号、逗号或花括号。
func cidrArray(prefixes []string) string {
	b := make([]byte, 0, 20*len(prefixes)+2)
	b = append(b, '{')
	n := 0
	for _, p := range prefixes {
		if !cidrText(p) {
			continue
		}
		if n > 0 {
			b = append(b, ',')
		}
		b = append(b, p...)
		n++
	}
	return string(append(b, '}'))
}

func cidrText(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == '.' || c == ':' || c == '/' {
			continue
		}
		return false
	}
	return true
}

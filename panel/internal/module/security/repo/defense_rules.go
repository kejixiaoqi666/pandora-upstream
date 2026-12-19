package repo

// 面板下发的防御规则、签名密钥、策略预置与最近一次编译的规则包（迁移 00075_node_defense_rules.sql）。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// DefenseRuleRow 是一条 L4 / L5 规则。Evidence 是 jsonb 文本（字符串数组）。
type DefenseRuleRow struct {
	ID          int64      `gorm:"column:id"`
	Prefix      string     `gorm:"column:prefix"`
	Level       int16      `gorm:"column:level"`
	Reason      int16      `gorm:"column:reason"`
	Origin      string     `gorm:"column:origin"`
	Status      string     `gorm:"column:status"`
	Note        string     `gorm:"column:note"`
	Evidence    string     `gorm:"column:evidence"`
	Strikes     int32      `gorm:"column:strikes"`
	TTLSeconds  int32      `gorm:"column:ttl_seconds"`
	CreatedBy   *uuid.UUID `gorm:"column:created_by"`
	CreatedAt   time.Time  `gorm:"column:created_at"`
	ExpiresAt   time.Time  `gorm:"column:expires_at"`
	Permanent   bool       `gorm:"column:permanent"`
	ActivatedAt *time.Time `gorm:"column:activated_at"`
	ConfirmedBy *uuid.UUID `gorm:"column:confirmed_by"`
	ConfirmedAt *time.Time `gorm:"column:confirmed_at"`
	RevokedBy   *uuid.UUID `gorm:"column:revoked_by"`
	RevokedAt   *time.Time `gorm:"column:revoked_at"`
}

const defenseRuleCols = `id, prefix::text AS prefix, level, reason, origin, status, note, evidence::text AS evidence, strikes, ttl_seconds,
	created_by, created_at, expires_at, permanent, activated_at, confirmed_by, confirmed_at, revoked_by, revoked_at`

// InsertDefenseRule 新增一条规则；同一前缀同一级别已有在途（待确认或生效）的规则时返回 inserted=false。
func (r *Repo) InsertDefenseRule(ctx context.Context, in DefenseRuleRow) (id int64, inserted bool, err error) {
	var out []struct {
		ID int64 `gorm:"column:id"`
	}
	err = r.d.Conn(ctx).Raw(`
		INSERT INTO node_defense_rules
		  (prefix, level, reason, origin, status, note, evidence, strikes, ttl_seconds, created_by, created_at, expires_at, permanent, activated_at, confirmed_by, confirmed_at)
		VALUES (?::cidr, ?, ?, ?, ?, ?, ?::jsonb, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (prefix, level) WHERE status IN ('pending', 'active') DO NOTHING
		RETURNING id`,
		in.Prefix, in.Level, in.Reason, in.Origin, in.Status, in.Note, in.Evidence, in.Strikes, in.TTLSeconds, in.CreatedBy,
		in.CreatedAt, in.ExpiresAt, in.Permanent, in.ActivatedAt, in.ConfirmedBy, in.ConfirmedAt).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return 0, false, err
	}
	return out[0].ID, true, nil
}

// GetDefenseRule 按 id 读一条规则。
func (r *Repo) GetDefenseRule(ctx context.Context, id int64) (DefenseRuleRow, bool, error) {
	var out []DefenseRuleRow
	if err := r.d.Conn(ctx).Raw(`SELECT `+defenseRuleCols+` FROM node_defense_rules WHERE id = ?`, id).Scan(&out).Error; err != nil || len(out) == 0 {
		return DefenseRuleRow{}, false, err
	}
	return out[0], true, nil
}

// ListDefenseRules 列出全部在途（待确认、生效）的规则（条数受 DefenseRuleMax 约束），以及 since 之后撤销或到期的最近
// historyLimit 条；在途的在前。在途的不截断：截断会让管理员看不到、撤不掉还在下发的规则（永久规则尤其不会自己消失）。
func (r *Repo) ListDefenseRules(ctx context.Context, since time.Time, historyLimit int) ([]DefenseRuleRow, error) {
	var out []DefenseRuleRow
	err := r.d.Conn(ctx).Raw(`
		SELECT * FROM (
		  SELECT `+defenseRuleCols+` FROM node_defense_rules WHERE status IN ('pending', 'active')
		  UNION ALL
		  (SELECT `+defenseRuleCols+` FROM node_defense_rules
		    WHERE status NOT IN ('pending', 'active') AND coalesce(revoked_at, expires_at) >= ?
		    ORDER BY created_at DESC, id DESC LIMIT ?)
		) r
		 ORDER BY (status IN ('pending', 'active')) DESC, (status = 'pending') DESC, created_at DESC, id DESC`, since, historyLimit).Scan(&out).Error
	return out, err
}

// ActiveDefenseRules 列出此刻生效（状态 active 且没到期）的规则。
func (r *Repo) ActiveDefenseRules(ctx context.Context, now time.Time) ([]DefenseRuleRow, error) {
	var out []DefenseRuleRow
	err := r.d.Conn(ctx).Raw(`
		SELECT `+defenseRuleCols+` FROM node_defense_rules WHERE status = 'active' AND expires_at > ? ORDER BY id`, now).Scan(&out).Error
	return out, err
}

// ExpireDefenseRules 把到期的在途规则（含没人确认的提议）标为 expired，返回改了几条。
func (r *Repo) ExpireDefenseRules(ctx context.Context, now time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		UPDATE node_defense_rules SET status = 'expired' WHERE status IN ('pending', 'active') AND expires_at <= ?`, now)
	return res.RowsAffected, res.Error
}

// ActivateDefenseRule 把待确认的提议转为生效，到期时间从 at 起按 ttl 重算；不是待确认（或提议已到期）返回 false。
func (r *Repo) ActivateDefenseRule(ctx context.Context, id int64, by *uuid.UUID, at time.Time, ttlSeconds int32) (bool, error) {
	res := r.d.Conn(ctx).Exec(`
		UPDATE node_defense_rules
		   SET status = 'active', activated_at = ?::timestamptz, expires_at = ?::timestamptz + make_interval(secs => ?),
		       ttl_seconds = ?, confirmed_by = ?, confirmed_at = ?::timestamptz
		 WHERE id = ? AND status = 'pending' AND expires_at > ?::timestamptz`, at, at, ttlSeconds, ttlSeconds, by, at, id, at)
	return res.RowsAffected == 1, res.Error
}

// RevokeDefenseRule 撤销一条在途规则，返回撤销前的内容；已经不在途返回 false。
func (r *Repo) RevokeDefenseRule(ctx context.Context, id int64, by *uuid.UUID, at time.Time) (DefenseRuleRow, bool, error) {
	var out []DefenseRuleRow
	err := r.d.Conn(ctx).Raw(`
		WITH old AS (SELECT `+defenseRuleCols+` FROM node_defense_rules WHERE id = ? AND status IN ('pending', 'active') FOR UPDATE),
		     upd AS (UPDATE node_defense_rules n SET status = 'revoked', revoked_by = ?, revoked_at = ? FROM old WHERE n.id = old.id RETURNING n.id)
		SELECT old.* FROM old JOIN upd ON upd.id = old.id`, id, by, at).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return DefenseRuleRow{}, false, err
	}
	return out[0], true, nil
}

// ExtendDefenseRule 给生效中的规则续期并记下重犯次数：到期时间只增不减。
func (r *Repo) ExtendDefenseRule(ctx context.Context, id int64, at time.Time, ttlSeconds, strikes int32, evidence string) (bool, error) {
	res := r.d.Conn(ctx).Exec(`
		UPDATE node_defense_rules
		   SET expires_at = GREATEST(expires_at, ?::timestamptz + make_interval(secs => ?)),
		       ttl_seconds = GREATEST(ttl_seconds, ?), strikes = GREATEST(strikes, ?), evidence = ?::jsonb
		 WHERE id = ? AND status = 'active' AND expires_at > ?::timestamptz`, at, ttlSeconds, ttlSeconds, strikes, evidence, id, at)
	return res.RowsAffected == 1, res.Error
}

// DefenseRuleStrikes 返回这个前缀的 L4 规则在 since 之后出现过的最大重犯次数（没有记录是 0）。
func (r *Repo) DefenseRuleStrikes(ctx context.Context, prefix string, since time.Time) (int32, error) {
	var out []struct {
		N int32 `gorm:"column:n"`
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT coalesce(max(strikes), 0)::int AS n FROM node_defense_rules
		 WHERE prefix = ?::cidr AND level = 4 AND status <> 'revoked' AND created_at >= ?`, prefix, since).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return 0, err
	}
	return out[0].N, nil
}

// DefenseSigningKeyRow 是规则包的签名密钥（私钥已封存）。
type DefenseSigningKeyRow struct {
	KeyID         string    `gorm:"column:key_id"`
	PublicKey     []byte    `gorm:"column:public_key"`
	PrivateSealed []byte    `gorm:"column:private_sealed"`
	CreatedAt     time.Time `gorm:"column:created_at"`
}

// GetDefenseSigningKey 读签名密钥；还没生成返回 false。
func (r *Repo) GetDefenseSigningKey(ctx context.Context) (DefenseSigningKeyRow, bool, error) {
	var out []DefenseSigningKeyRow
	if err := r.d.Conn(ctx).Raw(`SELECT key_id, public_key, private_sealed, created_at FROM node_defense_signing_key WHERE id`).Scan(&out).Error; err != nil || len(out) == 0 {
		return DefenseSigningKeyRow{}, false, err
	}
	return out[0], true, nil
}

// InsertDefenseSigningKeyIfAbsent 存签名密钥；已有则不动（并发初始化时只有一个赢）。
func (r *Repo) InsertDefenseSigningKeyIfAbsent(ctx context.Context, in DefenseSigningKeyRow) error {
	return r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_signing_key (id, key_id, public_key, private_sealed, created_at) VALUES (true, ?, ?, ?, ?)
		ON CONFLICT (id) DO NOTHING`, in.KeyID, in.PublicKey, in.PrivateSealed, in.CreatedAt).Error
}

// DefensePolicyRow 是一条策略预置。
type DefensePolicyRow struct {
	Key       string     `gorm:"column:key"`
	Mode      string     `gorm:"column:mode"`
	Revision  int64      `gorm:"column:revision"`
	Note      string     `gorm:"column:note"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
	UpdatedBy *uuid.UUID `gorm:"column:updated_by"`
}

// GetDefensePolicy 读一条策略；不存在返回 false。
func (r *Repo) GetDefensePolicy(ctx context.Context, key string) (DefensePolicyRow, bool, error) {
	var out []DefensePolicyRow
	if err := r.d.Conn(ctx).Raw(`SELECT key, mode, revision, note, updated_at, updated_by FROM node_defense_policies WHERE key = ?`, key).Scan(&out).Error; err != nil || len(out) == 0 {
		return DefensePolicyRow{}, false, err
	}
	return out[0], true, nil
}

// UpdateDefensePolicy 改策略的模式并把修订号加一，返回新值。
func (r *Repo) UpdateDefensePolicy(ctx context.Context, key, mode, note string, by *uuid.UUID, at time.Time) (DefensePolicyRow, error) {
	var out []DefensePolicyRow
	err := r.d.Conn(ctx).Raw(`
		UPDATE node_defense_policies SET mode = ?, note = ?, revision = revision + 1, updated_at = ?, updated_by = ?
		 WHERE key = ? RETURNING key, mode, revision, note, updated_at, updated_by`, mode, note, at, by, key).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return DefensePolicyRow{}, err
	}
	return out[0], nil
}

// DefenseBundleRow 是最近一次编译并签名的规则包。Notes 是 jsonb 文本（字符串数组）：编译时发生的、值得后台看到的事。
type DefenseBundleRow struct {
	Seq          int64     `gorm:"column:seq"`
	ContentHash  []byte    `gorm:"column:content_hash"`
	Bundle       []byte    `gorm:"column:bundle"`
	Signature    []byte    `gorm:"column:signature"`
	KeyID        string    `gorm:"column:key_id"`
	IssuedAt     time.Time `gorm:"column:issued_at"`
	RuleCount    int32     `gorm:"column:rule_count"`
	ManualCount  int32     `gorm:"column:manual_count"`
	AutoCount    int32     `gorm:"column:auto_count"`
	PolicyCount  int32     `gorm:"column:policy_count"`
	SkippedCount int32     `gorm:"column:skipped_count"`
	PolicyMode   string    `gorm:"column:policy_mode"`
	Notes        string    `gorm:"column:notes"`
}

// GetDefenseBundle 读最近一次的规则包；还没编译过返回 false。
func (r *Repo) GetDefenseBundle(ctx context.Context) (DefenseBundleRow, bool, error) {
	var out []DefenseBundleRow
	err := r.d.Conn(ctx).Raw(`
		SELECT seq, content_hash, bundle, signature, key_id, issued_at, rule_count, manual_count, auto_count, policy_count, skipped_count,
		       policy_mode, notes::text AS notes
		  FROM node_defense_bundle WHERE id`).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return DefenseBundleRow{}, false, err
	}
	return out[0], true, nil
}

// DefenseBundleHead 只读当前规则包的序号与签发时间（不读包体）；还没编译过返回 false。
// 防御总览与每分钟的告警评估用它判断节点是不是真的停在旧包上。
func (r *Repo) DefenseBundleHead(ctx context.Context) (int64, time.Time, bool, error) {
	var out []struct {
		Seq      int64     `gorm:"column:seq"`
		IssuedAt time.Time `gorm:"column:issued_at"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT seq, issued_at FROM node_defense_bundle WHERE id`).Scan(&out).Error; err != nil || len(out) == 0 {
		return 0, time.Time{}, false, err
	}
	return out[0].Seq, out[0].IssuedAt, true, nil
}

// SaveDefenseBundle 存新编译的规则包；序号必须比库里的大（否则返回 false，说明别的实例已经发了更新的）。
func (r *Repo) SaveDefenseBundle(ctx context.Context, in DefenseBundleRow) (bool, error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_bundle AS b
		  (id, seq, content_hash, bundle, signature, key_id, issued_at, rule_count, manual_count, auto_count, policy_count, skipped_count, policy_mode, notes)
		VALUES (true, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?::jsonb)
		ON CONFLICT (id) DO UPDATE SET
		  seq = EXCLUDED.seq, content_hash = EXCLUDED.content_hash, bundle = EXCLUDED.bundle, signature = EXCLUDED.signature,
		  key_id = EXCLUDED.key_id, issued_at = EXCLUDED.issued_at, rule_count = EXCLUDED.rule_count, manual_count = EXCLUDED.manual_count,
		  auto_count = EXCLUDED.auto_count, policy_count = EXCLUDED.policy_count, skipped_count = EXCLUDED.skipped_count,
		  policy_mode = EXCLUDED.policy_mode, notes = EXCLUDED.notes
		 WHERE b.seq < EXCLUDED.seq`,
		in.Seq, in.ContentHash, in.Bundle, in.Signature, in.KeyID, in.IssuedAt, in.RuleCount, in.ManualCount, in.AutoCount,
		in.PolicyCount, in.SkippedCount, in.PolicyMode, in.Notes)
	return res.RowsAffected == 1, res.Error
}

// defenseCompileLockKey 是规则编译的事务级咨询锁（多个面板实例同时编译时只放一个进去）。
const defenseCompileLockKey = 7_246_100_075

// LockDefenseCompile 在调用方的事务里取编译锁；事务结束自动释放。
func (r *Repo) LockDefenseCompile(ctx context.Context) error {
	return r.d.Conn(ctx).Exec(`SELECT pg_advisory_xact_lock(?)`, defenseCompileLockKey).Error
}

// DefenseRuleCounts 是总览「需要你看的」要的规则计数。
type DefenseRuleCounts struct {
	// Pending 是等人确认的 L5 提议数（status = pending 且还没过提议有效期）。
	Pending int64 `gorm:"column:pending"`
	// Active 是此刻生效的规则数（status = active 且未到期）。
	Active int64 `gorm:"column:active"`
	// AutoSince 是 since 之后决策引擎自动建的规则数（不含人工），不论现在什么状态。
	AutoSince int64 `gorm:"column:auto_since"`
}

// DefenseRuleCounts 一条 SQL 读三个计数。
func (r *Repo) DefenseRuleCounts(ctx context.Context, now, since time.Time) (DefenseRuleCounts, error) {
	var out DefenseRuleCounts
	err := r.d.Conn(ctx).Raw(`
		SELECT (count(*) FILTER (WHERE status = 'pending' AND expires_at > ?))::bigint AS pending,
		       (count(*) FILTER (WHERE status = 'active' AND expires_at > ?))::bigint AS active,
		       (count(*) FILTER (WHERE origin = 'auto' AND created_at >= ?))::bigint AS auto_since
		  FROM node_defense_rules
		 WHERE status IN ('pending', 'active') OR created_at >= ?`, now, now, since, since).Scan(&out).Error
	return out, err
}

// DefenseServers 列出每台上过防御报告的服务器最近一份状态（按名字排序）。
func (r *Repo) DefenseServers(ctx context.Context) ([]DefenseServerRow, error) {
	var out []DefenseServerRow
	err := r.d.Conn(ctx).Raw(`
		SELECT d.server_id, d.boot_id, d.reported_at, d.mode, d.tracked_sources, d.throttled_handshakes, d.refused_fallbacks,
		       d.tarpitted, d.udp_observed, d.would_degrade, d.would_tarpit, d.degraded_events, d.panics, d.tripped, d.dropped_buckets,
		       d.effective_levels, d.applied_revision,
		       d.rules_seq, d.rules_active, d.rules_rejected, d.breaker_trips, d.rule_drops, d.would_rule_drop, d.grey_applied, d.would_grey
		  FROM node_defense_status d`).Scan(&out).Error
	return out, err
}

// DefenseHourlyTotals 返回 [since, until) 内每个有数据的小时的事件总数（所有服务器、所有来源合计），按小时升序。
func (r *Repo) DefenseHourlyTotals(ctx context.Context, since, until time.Time) ([]DefenseHourRow, error) {
	var out []DefenseHourRow
	err := r.d.Conn(ctx).Raw(`
		SELECT hour_start AS hour, sum(event_count)::bigint AS events, count(DISTINCT source)::bigint AS sources
		  FROM node_defense_hourly WHERE hour_start >= ? AND hour_start < ? GROUP BY hour_start ORDER BY hour_start`, since, until).Scan(&out).Error
	return out, err
}

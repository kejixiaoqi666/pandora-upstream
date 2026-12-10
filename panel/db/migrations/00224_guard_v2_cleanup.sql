-- +goose Up
-- 节点在线统计与扫描关联数据清洗、Guard v2 三轨判定落库、唯一诱饵人工审核队列与家庭合用 5 分钟短时断连（002）。
--   1. node_alive_ips / node_usage_daily 增加 source_kind：区分住宅/移动(res_mob)、机房(datacenter)、自有(own)、共用中转(relay)、未知(unknown)；
--   2. guard_settings 增加 couse_disconnect（默认关闭 false）与 couse_disconnect_minutes（默认 5 分钟，1-60）；
--   3. guard_verdicts 增加 Guard v2 三轨分数、处置结论、人工审核标记、只留档备注与可解释证据链；
--   4. guard_canary_bindings 持久化观察组唯一诱饵凭据、领走先验、状态推进与一键回滚审计（必须人工审核确认才入组）；
--   5. guard_co_use_disconnects 记录基于清洁出口 IP 超限触发的短时断连租约（到期自动恢复，不封号不进内鬼组）。
--
-- 锁与耗时：已有表加列均带常量缺省值（PG 11+ 只改目录、不重写表），新建两张空表与小部分索引；lock_timeout 5 秒兜底。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚；Down 按逆序删除新增列、索引与两张新表，有未恢复的限速租约时拒绝回退。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

ALTER TABLE node_usage_daily
  ADD COLUMN source_kind text NOT NULL DEFAULT 'unknown'
  CHECK (source_kind IN ('res_mob', 'datacenter', 'own', 'relay', 'unknown'));

ALTER TABLE node_alive_ips
  ADD COLUMN source_kind text NOT NULL DEFAULT 'unknown'
  CHECK (source_kind IN ('res_mob', 'datacenter', 'own', 'relay', 'unknown'));

CREATE INDEX node_alive_ips_clean_seen_idx
  ON node_alive_ips (last_seen_at, subscription_id)
  WHERE source_kind NOT IN ('own', 'relay');

ALTER TABLE guard_settings
  ADD COLUMN couse_disconnect boolean NOT NULL DEFAULT false,
  ADD COLUMN couse_disconnect_minutes integer NOT NULL DEFAULT 5 CHECK (couse_disconnect_minutes BETWEEN 1 AND 60);

ALTER TABLE guard_verdicts
  ADD COLUMN disposition text NOT NULL DEFAULT ''
    CHECK (disposition IN ('', 'none', 'co_use_watch', 'observe', 'watch_group', 'resell_action', 'insider_candidate', 'abuse_block')),
  ADD COLUMN primary_track text NOT NULL DEFAULT ''
    CHECK (primary_track IN ('', 'leak', 'abuse', 'resell')),
  ADD COLUMN leak_score integer NOT NULL DEFAULT 0 CHECK (leak_score >= 0),
  ADD COLUMN abuse_score integer NOT NULL DEFAULT 0 CHECK (abuse_score >= 0),
  ADD COLUMN resell_score integer NOT NULL DEFAULT 0 CHECK (resell_score >= 0),
  ADD COLUMN manual_review_required boolean NOT NULL DEFAULT false,
  ADD COLUMN archive_only_note text NOT NULL DEFAULT '' CHECK (char_length(archive_only_note) <= 500),
  ADD COLUMN v2_evidence jsonb NOT NULL DEFAULT '{}'::jsonb;

CREATE INDEX guard_verdicts_review_queue_idx
  ON guard_verdicts (leak_score DESC, user_id)
  WHERE manual_review_required = true;

CREATE TABLE guard_canary_bindings (
  binding_id         text PRIMARY KEY CHECK (char_length(binding_id) BETWEEN 8 AND 64),
  watch_group_id     bigint REFERENCES guard_watch_groups (id),
  subscription_id    uuid NOT NULL,
  user_id            uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  approved_by        text NOT NULL CHECK (char_length(approved_by) BETWEEN 1 AND 64),
  approved_at        timestamptz NOT NULL,
  epoch              integer NOT NULL CHECK (epoch >= 0),
  bait_ip            text NOT NULL CHECK (char_length(bait_ip) BETWEEN 1 AND 64),
  bait_port          integer NOT NULL CHECK (bait_port BETWEEN 1 AND 65535),
  bait_host          text NOT NULL CHECK (char_length(bait_host) BETWEEN 1 AND 253),
  bait_sni           text NOT NULL CHECK (char_length(bait_sni) BETWEEN 1 AND 253),
  status             text NOT NULL CHECK (status IN ('observing', 'confirmed_insider', 'cleared', 'rolled_back')),
  assigned_at        timestamptz NOT NULL,
  first_delivered_at timestamptz,
  last_delivered_at  timestamptz,
  delivered_pulls    integer NOT NULL DEFAULT 0 CHECK (delivered_pulls >= 0),
  self_check_hits    integer NOT NULL DEFAULT 0 CHECK (self_check_hits >= 0),
  hostile_hits       integer NOT NULL DEFAULT 0 CHECK (hostile_hits >= 0),
  last_hostile_at    timestamptz,
  decided_at         timestamptz,
  decision_reason    text NOT NULL DEFAULT '' CHECK (char_length(decision_reason) <= 500),
  retired            boolean NOT NULL DEFAULT false,
  rollback_by        text NOT NULL DEFAULT '' CHECK (char_length(rollback_by) <= 64),
  rollback_reason    text NOT NULL DEFAULT '' CHECK (char_length(rollback_reason) <= 500),
  rolled_back_at     timestamptz
);

CREATE INDEX guard_canary_bindings_user_idx ON guard_canary_bindings (user_id, assigned_at DESC);
CREATE INDEX guard_canary_bindings_status_idx ON guard_canary_bindings (status, assigned_at DESC);
CREATE UNIQUE INDEX guard_canary_bindings_active_sub_idx
  ON guard_canary_bindings (subscription_id)
  WHERE retired = false AND status = 'observing';

CREATE TABLE guard_co_use_disconnects (
  id                 uuid PRIMARY KEY DEFAULT uuidv7(),
  subscription_id    uuid NOT NULL,
  user_id            uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  peak_devices       integer NOT NULL CHECK (peak_devices > 0),
  device_limit       integer NOT NULL CHECK (device_limit > 0),
  disconnected_at    timestamptz NOT NULL,
  blocked_until      timestamptz NOT NULL CHECK (blocked_until > disconnected_at),
  restored_at        timestamptz,
  restore_reason     text NOT NULL DEFAULT '' CHECK (char_length(restore_reason) <= 120),
  throttle_applied   boolean NOT NULL DEFAULT false,
  prev_throttle_kbps integer
);

CREATE INDEX guard_co_use_disconnects_active_idx
  ON guard_co_use_disconnects (subscription_id, blocked_until)
  WHERE restored_at IS NULL;
CREATE INDEX guard_co_use_disconnects_user_idx
  ON guard_co_use_disconnects (user_id, disconnected_at DESC);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

-- 还有未恢复的 1 kbps 限速租约时拒绝回退：原限速只存在租约表里，删表会让订阅永远停在 1 kbps。
-- 先在后台关掉「家庭合用短时断连」，等巡检把租约恢复完（restored_at 非空）再退。
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM guard_co_use_disconnects WHERE restored_at IS NULL AND throttle_applied) THEN
    RAISE EXCEPTION '还有未恢复的合用断连限速租约，先关闭 couse_disconnect 并等租约恢复完再回退迁移';
  END IF;
END
$$;
-- +goose StatementEnd

DROP TABLE guard_co_use_disconnects;
DROP TABLE guard_canary_bindings;

DROP INDEX guard_verdicts_review_queue_idx;
ALTER TABLE guard_verdicts
  DROP COLUMN v2_evidence,
  DROP COLUMN archive_only_note,
  DROP COLUMN manual_review_required,
  DROP COLUMN resell_score,
  DROP COLUMN abuse_score,
  DROP COLUMN leak_score,
  DROP COLUMN primary_track,
  DROP COLUMN disposition;

ALTER TABLE guard_settings
  DROP COLUMN couse_disconnect_minutes,
  DROP COLUMN couse_disconnect;

DROP INDEX node_alive_ips_clean_seen_idx;
ALTER TABLE node_alive_ips DROP COLUMN source_kind;
ALTER TABLE node_usage_daily DROP COLUMN source_kind;

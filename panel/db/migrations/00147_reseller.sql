-- +goose Up
-- 分销（2026-11-13 批 9，用户定「用户自己有一个专门批量转卖的后台……申请要人工审核」）：
--   reseller_applications：申请历史，只追加加状态更新；每人同时至多一条待审（部分唯一索引）。审核通过才建 resellers 行。
--   resellers：分销商。brand_name 是分销商自己设的品牌名，用作他卖出的订阅在 App 里的配置名（不露站点名）。
--   属主 reseller 模块；订阅、订单、余额仍归各自模块，这里只记谁是分销商。
--
-- 锁与耗时：新建两张空表，只加对 users 的外键，瞬间完成；CREATE OR REPLACE purge_user_data 只改目录。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

CREATE TABLE reseller_applications (
  id              uuid        PRIMARY KEY DEFAULT uuidv7(),
  user_id         uuid        NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  contact         text        NOT NULL CHECK (char_length(btrim(contact)) BETWEEN 1 AND 100),
  channel         text        NOT NULL CHECK (char_length(channel) <= 500),
  expected_volume text        NOT NULL CHECK (char_length(expected_volume) <= 100),
  status          text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
  reviewed_by     uuid        REFERENCES users (id) ON DELETE RESTRICT,
  reviewed_at     timestamptz,
  reject_reason   text        CHECK (reject_reason IS NULL OR char_length(reject_reason) <= 200),
  created_at      timestamptz NOT NULL DEFAULT now(),
  -- 待审时没有审核信息；审过的一定有审核时刻；只有驳回才带原因
  CONSTRAINT reseller_applications_review_shape CHECK (
    (status = 'pending') = (reviewed_at IS NULL)
    AND (reject_reason IS NULL OR status = 'rejected'))
);
CREATE UNIQUE INDEX reseller_applications_one_pending ON reseller_applications (user_id) WHERE status = 'pending';
CREATE INDEX reseller_applications_status_idx ON reseller_applications (status, created_at DESC);
CREATE INDEX reseller_applications_user_idx ON reseller_applications (user_id, created_at DESC);

CREATE TABLE resellers (
  user_id     uuid        PRIMARY KEY REFERENCES users (id) ON DELETE RESTRICT,
  status      text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
  brand_name  text        NOT NULL DEFAULT '' CHECK (char_length(brand_name) <= 40),
  note        text        NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  approved_by uuid        REFERENCES users (id) ON DELETE RESTRICT,
  approved_at timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);

-- purge_user_data（彻底清除已注销用户）：与 00136 相同，多删这两张表里他的行（replica 期间外键不跑，必须显式删）。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_user_data(p_user uuid) RETURNS jsonb
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
SET statement_timeout = '60s'
AS $$
DECLARE
  v_counts jsonb;
  v_subs   uuid[];
  v_pinned uuid[];
  v_drop   uuid[];
  v_tk     uuid[];
BEGIN
  IF p_user IS NULL THEN
    RAISE EXCEPTION '用户 id 不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM users WHERE id = p_user AND status = 'deleted') THEN
    RAISE EXCEPTION '只能清除已注销的用户' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF EXISTS (SELECT 1 FROM admins WHERE user_id = p_user) THEN
    RAISE EXCEPTION '管理员账号不能清除' USING ERRCODE = 'invalid_parameter_value';
  END IF;

  v_counts := user_purge_counts(p_user);

  SELECT coalesce(array_agg(id), '{}') INTO v_subs FROM subscriptions WHERE user_id = p_user;
  SELECT coalesce(array_agg(DISTINCT s), '{}') INTO v_pinned FROM (
    SELECT subscription_id AS s FROM orders WHERE user_id = p_user AND subscription_id IS NOT NULL
    UNION
    SELECT subscription_id FROM gift_card_redemptions WHERE user_id = p_user AND subscription_id IS NOT NULL
  ) x;
  SELECT coalesce(array_agg(id), '{}') INTO v_drop FROM unnest(v_subs) AS id WHERE NOT (id = ANY (v_pinned));
  SELECT coalesce(array_agg(id), '{}') INTO v_tk FROM tickets WHERE user_id = p_user;

  -- 订阅名下的明细（保留的订阅行也清空明细）
  DELETE FROM node_user_traffic_hourly WHERE subscription_id = ANY (v_subs);
  DELETE FROM node_usage_daily         WHERE subscription_id = ANY (v_subs);
  DELETE FROM node_alive_ips           WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_usage_daily WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_fetch_log   WHERE subscription_id = ANY (v_subs);
  DELETE FROM quota_balances           WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_events      WHERE subscription_id = ANY (v_subs);
  DELETE FROM traffic_reset_logs       WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_credentials WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_trials      WHERE user_id = p_user;
  DELETE FROM subscriptions            WHERE id = ANY (v_drop);
  UPDATE subscriptions SET label = NULL WHERE id = ANY (v_pinned);
  UPDATE orders SET subscription_label = NULL WHERE user_id = p_user AND subscription_label IS NOT NULL;

  DELETE FROM node_grants WHERE user_id = p_user;

  -- 工单
  DELETE FROM ticket_attachment_blobs  WHERE attachment_id IN (SELECT id FROM ticket_attachments WHERE ticket_id = ANY (v_tk) OR user_id = p_user);
  DELETE FROM ticket_attachments       WHERE ticket_id = ANY (v_tk) OR user_id = p_user;
  DELETE FROM telegram_ticket_messages WHERE ticket_id = ANY (v_tk);
  DELETE FROM ticket_messages          WHERE ticket_id = ANY (v_tk);
  DELETE FROM tickets                  WHERE id = ANY (v_tk);

  -- 通知、Telegram、验证码
  DELETE FROM notification_deliveries  WHERE user_id = p_user;
  DELETE FROM notification_inbox       WHERE user_id = p_user;
  DELETE FROM notification_preferences WHERE user_id = p_user;
  DELETE FROM notification_events      WHERE user_id = p_user;
  DELETE FROM telegram_bind_codes      WHERE user_id = p_user;
  DELETE FROM telegram_bindings        WHERE user_id = p_user;
  DELETE FROM verification_codes       WHERE user_id = p_user;

  -- 防御
  DELETE FROM guard_case_snapshots WHERE case_id IN (SELECT id FROM guard_cases WHERE user_id = p_user);
  DELETE FROM guard_cases          WHERE user_id = p_user;
  DELETE FROM guard_verdicts       WHERE user_id = p_user;
  DELETE FROM guard_rule_hits      WHERE user_id = p_user;
  DELETE FROM guard_login_sources  WHERE user_id = p_user;
  DELETE FROM guard_pull_daily     WHERE user_id = p_user;

  -- 分销（00147）：申请里有联系方式，分销商行有备注与品牌名
  DELETE FROM reseller_applications WHERE user_id = p_user;
  DELETE FROM resellers             WHERE user_id = p_user;


  -- 提现收款账号：只留占位（列有非空与长度检查）
  UPDATE withdrawals SET payout_sealed = '\x00'::bytea WHERE user_id = p_user;

  -- replica 期间外键不跑：核对保留下来的行没有悬空引用
  IF EXISTS (SELECT 1 FROM orders o WHERE o.subscription_id = ANY (v_drop))
     OR EXISTS (SELECT 1 FROM gift_card_redemptions g WHERE g.subscription_id = ANY (v_drop))
     OR EXISTS (SELECT 1 FROM ticket_messages m WHERE m.ticket_id = ANY (v_tk))
     OR EXISTS (SELECT 1 FROM ticket_attachments a WHERE a.ticket_id = ANY (v_tk) OR a.user_id = p_user)
     OR EXISTS (SELECT 1 FROM subscription_events e WHERE e.subscription_id = ANY (v_drop))
  THEN
    RAISE EXCEPTION '清除后仍有数据指向已删除的行，已整笔回滚' USING ERRCODE = 'integrity_constraint_violation';
  END IF;

  RETURN v_counts;
END $$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
-- 回滚后没有分销商与申请记录；他们开过的订阅、订单、余额不受影响（不引用这两张表）
-- 先还原 00136 的 purge_user_data，再删表（否则它引用不存在的表）
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_user_data(p_user uuid) RETURNS jsonb
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
SET statement_timeout = '60s'
AS $$
DECLARE
  v_counts jsonb;
  v_subs   uuid[];
  v_pinned uuid[];
  v_drop   uuid[];
  v_tk     uuid[];
BEGIN
  IF p_user IS NULL THEN
    RAISE EXCEPTION '用户 id 不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM users WHERE id = p_user AND status = 'deleted') THEN
    RAISE EXCEPTION '只能清除已注销的用户' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF EXISTS (SELECT 1 FROM admins WHERE user_id = p_user) THEN
    RAISE EXCEPTION '管理员账号不能清除' USING ERRCODE = 'invalid_parameter_value';
  END IF;

  v_counts := user_purge_counts(p_user);

  SELECT coalesce(array_agg(id), '{}') INTO v_subs FROM subscriptions WHERE user_id = p_user;
  SELECT coalesce(array_agg(DISTINCT s), '{}') INTO v_pinned FROM (
    SELECT subscription_id AS s FROM orders WHERE user_id = p_user AND subscription_id IS NOT NULL
    UNION
    SELECT subscription_id FROM gift_card_redemptions WHERE user_id = p_user AND subscription_id IS NOT NULL
  ) x;
  SELECT coalesce(array_agg(id), '{}') INTO v_drop FROM unnest(v_subs) AS id WHERE NOT (id = ANY (v_pinned));
  SELECT coalesce(array_agg(id), '{}') INTO v_tk FROM tickets WHERE user_id = p_user;

  -- 订阅名下的明细（保留的订阅行也清空明细）
  DELETE FROM node_user_traffic_hourly WHERE subscription_id = ANY (v_subs);
  DELETE FROM node_usage_daily         WHERE subscription_id = ANY (v_subs);
  DELETE FROM node_alive_ips           WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_usage_daily WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_fetch_log   WHERE subscription_id = ANY (v_subs);
  DELETE FROM quota_balances           WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_events      WHERE subscription_id = ANY (v_subs);
  DELETE FROM traffic_reset_logs       WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_credentials WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_trials      WHERE user_id = p_user;
  DELETE FROM subscriptions            WHERE id = ANY (v_drop);
  UPDATE subscriptions SET label = NULL WHERE id = ANY (v_pinned);
  UPDATE orders SET subscription_label = NULL WHERE user_id = p_user AND subscription_label IS NOT NULL;

  DELETE FROM node_grants WHERE user_id = p_user;

  -- 工单
  DELETE FROM ticket_attachment_blobs  WHERE attachment_id IN (SELECT id FROM ticket_attachments WHERE ticket_id = ANY (v_tk) OR user_id = p_user);
  DELETE FROM ticket_attachments       WHERE ticket_id = ANY (v_tk) OR user_id = p_user;
  DELETE FROM telegram_ticket_messages WHERE ticket_id = ANY (v_tk);
  DELETE FROM ticket_messages          WHERE ticket_id = ANY (v_tk);
  DELETE FROM tickets                  WHERE id = ANY (v_tk);

  -- 通知、Telegram、验证码
  DELETE FROM notification_deliveries  WHERE user_id = p_user;
  DELETE FROM notification_inbox       WHERE user_id = p_user;
  DELETE FROM notification_preferences WHERE user_id = p_user;
  DELETE FROM notification_events      WHERE user_id = p_user;
  DELETE FROM telegram_bind_codes      WHERE user_id = p_user;
  DELETE FROM telegram_bindings        WHERE user_id = p_user;
  DELETE FROM verification_codes       WHERE user_id = p_user;

  -- 防御
  DELETE FROM guard_case_snapshots WHERE case_id IN (SELECT id FROM guard_cases WHERE user_id = p_user);
  DELETE FROM guard_cases          WHERE user_id = p_user;
  DELETE FROM guard_verdicts       WHERE user_id = p_user;
  DELETE FROM guard_rule_hits      WHERE user_id = p_user;
  DELETE FROM guard_login_sources  WHERE user_id = p_user;
  DELETE FROM guard_pull_daily     WHERE user_id = p_user;


  -- 提现收款账号：只留占位（列有非空与长度检查）
  UPDATE withdrawals SET payout_sealed = '\x00'::bytea WHERE user_id = p_user;

  -- replica 期间外键不跑：核对保留下来的行没有悬空引用
  IF EXISTS (SELECT 1 FROM orders o WHERE o.subscription_id = ANY (v_drop))
     OR EXISTS (SELECT 1 FROM gift_card_redemptions g WHERE g.subscription_id = ANY (v_drop))
     OR EXISTS (SELECT 1 FROM ticket_messages m WHERE m.ticket_id = ANY (v_tk))
     OR EXISTS (SELECT 1 FROM ticket_attachments a WHERE a.ticket_id = ANY (v_tk) OR a.user_id = p_user)
     OR EXISTS (SELECT 1 FROM subscription_events e WHERE e.subscription_id = ANY (v_drop))
  THEN
    RAISE EXCEPTION '清除后仍有数据指向已删除的行，已整笔回滚' USING ERRCODE = 'integrity_constraint_violation';
  END IF;

  RETURN v_counts;
END $$;
-- +goose StatementEnd
DROP TABLE resellers;
DROP TABLE reseller_applications;

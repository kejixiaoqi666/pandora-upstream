-- +goose Up
-- 工单图片附件（00136）：用户在工单里发的图片。属主 support。
--
-- 设计（DEV-LEDGER「工单图片附件」）：
--   - 图片在服务端解码后重新编码（JPEG 或 PNG），库里只存重新编码的字节，原文不落库；没有文件名、没有磁盘文件。
--   - 元数据（ticket_attachments）与字节（ticket_attachment_blobs）分两张表：列表与详情只读元数据，
--     字节只在下载接口按 id 取。bytea 列 STORAGE EXTERNAL：图片本来就压过，不再让 TOAST 白压一遍。
--   - 短期数据：工单关闭时在同一事务里删掉（repo.UpdateTicket），定时任务 support:attachments_sweep 对账兜底；
--     所以附件表不挂禁删触发器。
--   - message_id 为空 = 已上传、还没随消息发出（建单前上传的 ticket_id 也为空），超过 1 小时由对账任务删掉。
--   - 有图的用户回复可以没有文字：放宽 ticket_messages 的正文检查（只放开「用户、空串」这一种），是否带图由 service 校验。
--   - purge_user_data 补上删附件（replica 期间外键不跑，必须显式删），并把附件算进残留引用检查；
--     user_purge_counts 不改（前端按固定键显示，附件跟着工单走）。
--
-- 锁与耗时：建两张新表瞬间完成；ticket_messages 换正文检查要 ACCESS EXCLUSIVE 并扫一遍全表校验
--   （行数是全部工单消息，万级，秒内）；CREATE OR REPLACE FUNCTION 不碰数据。
-- 预检：SELECT count(*) FROM ticket_messages;（预期万级以内）。
-- 失败回滚：整笔回滚，库保持 00135 的状态，拿不到锁（5 秒）就排查长事务后重跑。
-- 部署后照常重跑 configure-app-role.sql（新表的 DML 授权；函数是原地替换，EXECUTE 授权不变）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

CREATE TABLE ticket_attachments (
  id           uuid PRIMARY KEY DEFAULT uuidv7(),
  -- 建单前上传的为空，建单时填上
  ticket_id    uuid REFERENCES tickets (id) ON DELETE RESTRICT,
  -- 随哪条消息发出；为空 = 还没发出
  message_id   uuid REFERENCES ticket_messages (id) ON DELETE RESTRICT,
  -- 上传的人（工单的提单人）
  user_id      uuid NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  -- 重新编码后的格式，下载时原样作 Content-Type
  mime         text NOT NULL CHECK (mime IN ('image/jpeg', 'image/png')),
  width        integer NOT NULL CHECK (width BETWEEN 1 AND 10000),
  height       integer NOT NULL CHECK (height BETWEEN 1 AND 10000),
  byte_size    integer NOT NULL CHECK (byte_size BETWEEN 1 AND 3145728),
  thumb_width  integer NOT NULL CHECK (thumb_width BETWEEN 1 AND 10000),
  thumb_height integer NOT NULL CHECK (thumb_height BETWEEN 1 AND 10000),
  thumb_size   integer NOT NULL CHECK (thumb_size BETWEEN 1 AND 524288),
  -- 重新编码后字节的 SHA-256
  sha256       bytea NOT NULL CHECK (octet_length(sha256) = 32),
  created_at   timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ticket_attachments_message_needs_ticket CHECK (message_id IS NULL OR ticket_id IS NOT NULL)
);
-- 一张工单的附件（详情、计数、关单删除）
CREATE INDEX ticket_attachments_ticket_idx ON ticket_attachments (ticket_id, created_at) WHERE ticket_id IS NOT NULL;
CREATE INDEX ticket_attachments_message_idx ON ticket_attachments (message_id) WHERE message_id IS NOT NULL;
-- 每个账号的上传（暂存上限、注销清理）
CREATE INDEX ticket_attachments_user_idx ON ticket_attachments (user_id, created_at);
-- 对账：没发出的按上传时间过期
CREATE INDEX ticket_attachments_pending_idx ON ticket_attachments (created_at) WHERE message_id IS NULL;

CREATE TABLE ticket_attachment_blobs (
  attachment_id uuid PRIMARY KEY REFERENCES ticket_attachments (id) ON DELETE CASCADE,
  -- 与 byte_size、thumb_size 同一上限
  data          bytea NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 3145728),
  thumb         bytea NOT NULL CHECK (octet_length(thumb) BETWEEN 1 AND 524288)
);
ALTER TABLE ticket_attachment_blobs ALTER COLUMN data SET STORAGE EXTERNAL;
ALTER TABLE ticket_attachment_blobs ALTER COLUMN thumb SET STORAGE EXTERNAL;

-- 有图的用户回复可以不写字；客服与系统消息仍至少 1 个字
ALTER TABLE ticket_messages DROP CONSTRAINT ticket_messages_body_check;
ALTER TABLE ticket_messages ADD CONSTRAINT ticket_messages_body_check
  CHECK (char_length(body) BETWEEN 1 AND 5000 OR (author_kind = 'user' AND body = ''));

-- purge_user_data：与 00118 相同，多删附件（工单的与该用户暂存的），残留检查多一项附件。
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

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
-- 还原 00118 的 purge_user_data（附件表随后删掉）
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
     OR EXISTS (SELECT 1 FROM subscription_events e WHERE e.subscription_id = ANY (v_drop))
  THEN
    RAISE EXCEPTION '清除后仍有数据指向已删除的行，已整笔回滚' USING ERRCODE = 'integrity_constraint_violation';
  END IF;

  RETURN v_counts;
END $$;
-- +goose StatementEnd

-- 还原正文检查。Up 之后可能已有用户的空正文消息（只追加，不能删），所以 NOT VALID：只管以后写入的行。
ALTER TABLE ticket_messages DROP CONSTRAINT ticket_messages_body_check;
ALTER TABLE ticket_messages ADD CONSTRAINT ticket_messages_body_check CHECK (char_length(body) BETWEEN 1 AND 5000) NOT VALID;

DROP TABLE ticket_attachment_blobs;
DROP TABLE ticket_attachments;

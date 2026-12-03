-- +goose Up
-- 彻底删除用户（00118）：注销（匿名化）之后，再把用户名下的非账务数据物理清掉，并记一条不可逆的邮箱指纹，
-- 同邮箱日后再注册时标出来（有据可查）。
--
-- 做法与 00017 的 purge_subscription_fetch_log 一致：SECURITY DEFINER 以迁移角色执行，
-- session_replication_role = replica 只在函数执行期间让禁删、追加写触发器不触发（运行角色没有这些表的 DELETE 权限，
-- 也不能自己改这个设置）。replica 期间外键触发器也不跑，所以删完后函数自己核对：没有任何保留下来的行还指着被删的行，
-- 否则整笔回滚。
--
-- 删：工单与消息、订阅的流量与日志与凭据与事件与试用、没被订单或礼品卡兑换引用的订阅行、节点授权、通知与 Telegram 绑定与验证码、
--     防御（案件、判定、命中、登录来源）。
-- 留（去标识）：订单、支付、账本、佣金、提现（收款账号换成占位）、礼品卡兑换、推荐关系、旧订单、审计。
--     被订单或礼品卡兑换引用的订阅行必须留（订单对它有外键，已履约的新购单还有 CHECK 要求带订阅），只清掉名称。
--     users 行本身留着（别的账务表 RESTRICT 指着它），由 DeleteUser 的匿名化剥成只剩 id。
--
-- 锁与耗时：建表与建函数，瞬间完成；不碰存量行。函数运行时按用户 id 走各表的索引，行数与该用户的数据量成正比。
-- 预检：无。失败回滚：整笔回滚，库保持 00117 状态，排查后重试。
-- 部署后要重跑 panel/deploy/configure-app-role.sql（给运行角色授这两个函数的 EXECUTE）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 被彻底删除的身份记录：只存邮箱的不可逆指纹（HMAC，规整后），没有邮箱明文。
-- reregistered_* 在同邮箱再次注册时回填，后台用户详情据此标出「该邮箱曾被彻底删除」。
CREATE TABLE purged_identities (
  id                   uuid PRIMARY KEY DEFAULT uuidv7(),
  email_hmac           bytea NOT NULL CHECK (octet_length(email_hmac) = 32),
  purged_user_id       uuid NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  reason               text NOT NULL CHECK (char_length(reason) BETWEEN 5 AND 500),
  purged_at            timestamptz NOT NULL DEFAULT now(),
  reregistered_user_id uuid REFERENCES users (id) ON DELETE RESTRICT,
  reregistered_at      timestamptz,
  CONSTRAINT purged_identities_rereg_shape CHECK ((reregistered_user_id IS NULL) = (reregistered_at IS NULL))
);
CREATE INDEX purged_identities_email_idx ON purged_identities (email_hmac) WHERE reregistered_user_id IS NULL;
CREATE INDEX purged_identities_rereg_idx ON purged_identities (reregistered_user_id) WHERE reregistered_user_id IS NOT NULL;

-- 会被删的各类数据条数（预览与函数返回共用，只读）。
-- +goose StatementBegin
CREATE FUNCTION user_purge_counts(p_user uuid) RETURNS jsonb
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$
  WITH subs AS (SELECT id FROM subscriptions WHERE user_id = p_user),
       pinned AS (
         SELECT subscription_id AS id FROM orders WHERE user_id = p_user AND subscription_id IS NOT NULL
         UNION
         SELECT subscription_id FROM gift_card_redemptions WHERE user_id = p_user AND subscription_id IS NOT NULL
       ),
       tk AS (SELECT id FROM tickets WHERE user_id = p_user)
  SELECT jsonb_build_object(
    'tickets',                (SELECT count(*) FROM tk),
    'ticket_messages',        (SELECT count(*) FROM ticket_messages WHERE ticket_id IN (SELECT id FROM tk)),
    'subscriptions_deleted',  (SELECT count(*) FROM subs WHERE id NOT IN (SELECT id FROM pinned)),
    'subscriptions_kept',     (SELECT count(*) FROM subs WHERE id IN (SELECT id FROM pinned)),
    'subscription_events',    (SELECT count(*) FROM subscription_events WHERE subscription_id IN (SELECT id FROM subs)),
    'subscription_traffic',   (SELECT count(*) FROM node_user_traffic_hourly WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM node_usage_daily WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM subscription_usage_daily WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM quota_balances WHERE subscription_id IN (SELECT id FROM subs)),
    'subscription_logs',      (SELECT count(*) FROM subscription_fetch_log WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM node_alive_ips WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM traffic_reset_logs WHERE subscription_id IN (SELECT id FROM subs)),
    'subscription_credentials', (SELECT count(*) FROM subscription_credentials WHERE subscription_id IN (SELECT id FROM subs)),
    'notifications',          (SELECT count(*) FROM notification_inbox WHERE user_id = p_user)
                            + (SELECT count(*) FROM notification_events WHERE user_id = p_user)
                            + (SELECT count(*) FROM notification_deliveries WHERE user_id = p_user),
    'guard_records',          (SELECT count(*) FROM guard_cases WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_verdicts WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_rule_hits WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_login_sources WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_pull_daily WHERE user_id = p_user),
    'orders_kept',            (SELECT count(*) FROM orders WHERE user_id = p_user),
    'ledger_accounts_kept',   (SELECT count(*) FROM ledger_accounts WHERE owner_user_id = p_user),
    'commission_kept',        (SELECT count(*) FROM commission_entries WHERE referrer_user_id = p_user OR referee_user_id = p_user),
    'withdrawals_kept',       (SELECT count(*) FROM withdrawals WHERE user_id = p_user)
  );
$$;
-- +goose StatementEnd

-- 物理清掉一个已注销用户名下的非账务数据，返回清掉的条数（同 user_purge_counts）。
-- 只许对已注销（status = 'deleted'）的非管理员用户调用；每张表按用户 id 删，一个用户的数据量有限，不分批。
-- +goose StatementBegin
CREATE FUNCTION purge_user_data(p_user uuid) RETURNS jsonb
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

REVOKE ALL ON FUNCTION purge_user_data(uuid) FROM PUBLIC;

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP FUNCTION purge_user_data(uuid);
DROP FUNCTION user_purge_counts(uuid);
-- purged_identities 在 Down 里直接 DROP：它只存邮箱指纹，没有别处引用
DROP TABLE purged_identities;

-- +goose Up
-- 按服务器换代理身份的旧凭据宽限（外部 PR #225 的功能，xiaobai 12-19 定接受）。宽限表属 subscription；两个清除函数属 identity。
--   subscription_proxy_graces：按服务器换代理身份且 grace_hours > 0 时，换前的 proxy_uuid 记在这里，宽限期内照旧下发给
--   没被选中的服务器，被选中（涉事）的服务器立即不再下发（excluded_server_ids）。旧凭据用单独的 grace_node_uid
--   （从 subscriptions.node_uid 的同一序列取号，与任何订阅的 node_uid 不撞），节点端把它当成另一个用户：到期只撤这个号，
--   已换到新凭据的连接不受影响。到期、换链接、入内鬼组、终止、再次按服务器换身份时只写 ended_at，不删行：
--   迟到的流量、在线设备、访问留证与分流审计仍能按 grace_node_uid 归回原订阅。每份订阅同时至多一条未结束的。
--   rotated_to 是这次换成的新值：名单只在订阅的 proxy_uuid 还是它时才发旧值，所以之后不论哪一版程序再换一次身份
--   （包括只回滚程序期间旧程序换的，它不知道这张表），旧值都随之作废。
--   user_purge_counts、purge_user_data：彻底删除用户时连同宽限行与 grace_node_uid 名下的留证、审计一起清；
--   清除前先按 id 升序锁住名下订阅，免得和正在写宽限行的换身份事务交错时漏删。函数体以 00218 为底。
-- 回滚兼容：subscriptions 不改；旧程序不读这张表，换回后名单只发主凭据（宽限提前结束）。
-- 锁与耗时：建空表（外键要 subscriptions 的 SHARE ROW EXCLUSIVE 锁，挡写不挡读，瞬间完成）、替换两个函数（只改目录）。
-- 预检：SELECT to_regclass('public.subscription_proxy_graces');（应为 NULL）
-- 失败回滚：整个迁移一个事务，失败整笔回滚，库停在 00238；排查后重试。
-- 部署后照常重跑 panel/deploy/configure-app-role.sql（函数名与签名没变，登记不用改；CREATE OR REPLACE 保留原有授权）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE subscription_proxy_graces (
  grace_node_uid      bigint      PRIMARY KEY CHECK (grace_node_uid > 0),
  subscription_id     uuid        NOT NULL REFERENCES subscriptions (id) ON DELETE CASCADE,
  grace_proxy_uuid    uuid        NOT NULL,
  rotated_to          uuid        NOT NULL,
  excluded_server_ids uuid[]      NOT NULL DEFAULT '{}',
  expires_at          timestamptz NOT NULL,
  ended_at            timestamptz,
  created_at          timestamptz NOT NULL DEFAULT now(),
  CHECK (expires_at > created_at)
);

-- 每份订阅同时至多一条未结束的宽限；名单左联与到期扫描都走它
CREATE UNIQUE INDEX subscription_proxy_graces_open_sub_uidx ON subscription_proxy_graces (subscription_id) WHERE ended_at IS NULL;
CREATE INDEX subscription_proxy_graces_open_exp_idx ON subscription_proxy_graces (expires_at) WHERE ended_at IS NULL;
-- 已结束的按订阅反查（清除用户、外键级联）
CREATE INDEX subscription_proxy_graces_sub_idx ON subscription_proxy_graces (subscription_id);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION user_purge_counts(p_user uuid) RETURNS jsonb
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$
  WITH subs AS (SELECT id FROM subscriptions WHERE user_id = p_user),
       pinned AS (
         SELECT subscription_id AS id FROM orders WHERE user_id = p_user AND subscription_id IS NOT NULL
         UNION
         SELECT subscription_id FROM gift_card_redemptions WHERE user_id = p_user AND subscription_id IS NOT NULL
       ),
       tk AS (SELECT id FROM tickets WHERE user_id = p_user),
       uids AS (
         SELECT node_uid FROM subscriptions WHERE user_id = p_user
         UNION
         SELECT grace_node_uid FROM subscription_proxy_graces WHERE subscription_id IN (SELECT id FROM subs)
       ),
       toks AS (SELECT encode(token_hash, 'hex') AS h FROM subscription_credentials WHERE subscription_id IN (SELECT id FROM subs))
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
                            + (SELECT count(*) FROM traffic_reset_logs WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM access_daily WHERE node_uid IN (SELECT node_uid FROM uids))
                            + (SELECT count(*) FROM access_packed_daily WHERE node_uid IN (SELECT node_uid FROM uids))
                            + (SELECT count(*) FROM audit_daily WHERE node_uid IN (SELECT node_uid FROM uids)),
    'subscription_credentials', (SELECT count(*) FROM subscription_credentials WHERE subscription_id IN (SELECT id FROM subs)),
    'notifications',          (SELECT count(*) FROM notification_inbox WHERE user_id = p_user)
                            + (SELECT count(*) FROM notification_events WHERE user_id = p_user)
                            + (SELECT count(*) FROM notification_deliveries WHERE user_id = p_user),
    'guard_records',          (SELECT count(*) FROM guard_cases WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_verdicts WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_rule_hits WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_login_sources WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_pull_daily WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_gateway_history WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_sub_rule_hits WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM guard_sub_verdicts WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM guard_insider_account_events WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_watch_member_events WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_events WHERE token_hash <> '' AND token_hash IN (SELECT h FROM toks)),
    'orders_kept',            (SELECT count(*) FROM orders WHERE user_id = p_user),
    'ledger_accounts_kept',   (SELECT count(*) FROM ledger_accounts WHERE owner_user_id = p_user),
    'commission_kept',        (SELECT count(*) FROM commission_entries WHERE referrer_user_id = p_user OR referee_user_id = p_user),
    'withdrawals_kept',       (SELECT count(*) FROM withdrawals WHERE user_id = p_user)
  );
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_user_data(p_user uuid) RETURNS jsonb
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_counts jsonb;
  v_subs   uuid[];
  v_pinned uuid[];
  v_drop   uuid[];
  v_tk     uuid[];
  v_msgs   uuid[];
  v_uids   bigint[];
  v_tokens text[];
  v_fk     record;
  v_hit    boolean;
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

  -- 先按 id 升序锁住名下全部订阅（与 lockOwned、按服务器换身份同序）：正在给这些订阅写宽限行的事务提交后，
  -- 下面每条语句都看得到它写的行，不会漏删（宽限表不在外键级联里，replica 下也不级联）
  PERFORM 1 FROM subscriptions WHERE user_id = p_user ORDER BY id FOR UPDATE;

  v_counts := user_purge_counts(p_user);

  SELECT coalesce(array_agg(id), '{}') INTO v_subs FROM subscriptions WHERE user_id = p_user;
  SELECT coalesce(array_agg(DISTINCT s), '{}') INTO v_pinned FROM (
    SELECT subscription_id AS s FROM orders WHERE user_id = p_user AND subscription_id IS NOT NULL
    UNION
    SELECT subscription_id FROM gift_card_redemptions WHERE user_id = p_user AND subscription_id IS NOT NULL
  ) x;
  SELECT coalesce(array_agg(id), '{}') INTO v_drop FROM unnest(v_subs) AS id WHERE NOT (id = ANY (v_pinned));
  SELECT coalesce(array_agg(id), '{}') INTO v_tk FROM tickets WHERE user_id = p_user;
  SELECT coalesce(array_agg(id), '{}') INTO v_msgs FROM ticket_messages WHERE ticket_id = ANY (v_tk);
  SELECT coalesce(array_agg(u), '{}') INTO v_uids FROM (
    SELECT node_uid AS u FROM subscriptions WHERE id = ANY (v_subs)
    UNION
    SELECT grace_node_uid FROM subscription_proxy_graces WHERE subscription_id = ANY (v_subs)
  ) x;
  -- 拦截记录只存令牌哈希（十六进制），要在删凭据之前取出来
  SELECT coalesce(array_agg(encode(token_hash, 'hex')), '{}') INTO v_tokens FROM subscription_credentials WHERE subscription_id = ANY (v_subs);

  -- 订阅名下的明细（保留的订阅行也清空明细）
  DELETE FROM node_user_traffic_hourly WHERE subscription_id = ANY (v_subs);
  DELETE FROM node_usage_daily         WHERE subscription_id = ANY (v_subs);
  DELETE FROM node_alive_ips           WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_usage_daily WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_fetch_log   WHERE subscription_id = ANY (v_subs);
  DELETE FROM quota_balances           WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_events      WHERE subscription_id = ANY (v_subs);
  DELETE FROM traffic_reset_logs       WHERE subscription_id = ANY (v_subs);
  DELETE FROM guard_sub_rule_hits      WHERE subscription_id = ANY (v_subs);
  DELETE FROM guard_sub_verdicts       WHERE subscription_id = ANY (v_subs);
  DELETE FROM access_daily             WHERE node_uid = ANY (v_uids);
  DELETE FROM access_packed_daily      WHERE node_uid = ANY (v_uids);
  DELETE FROM audit_daily              WHERE node_uid = ANY (v_uids);
  DELETE FROM guard_events             WHERE token_hash <> '' AND token_hash = ANY (v_tokens);
  DELETE FROM subscription_proxy_graces WHERE subscription_id = ANY (v_subs);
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
  DELETE FROM ticket_message_revisions WHERE message_id = ANY (v_msgs);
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

  -- 网关历史包含用户来源与复核证据，彻底删除时同事务清除。
  DELETE FROM guard_gateway_history WHERE user_id = p_user;

  -- 防御
  DELETE FROM guard_case_snapshots WHERE case_id IN (SELECT id FROM guard_cases WHERE user_id = p_user);
  DELETE FROM guard_cases          WHERE user_id = p_user;
  DELETE FROM guard_verdicts       WHERE user_id = p_user;
  DELETE FROM guard_rule_hits      WHERE user_id = p_user;
  DELETE FROM guard_login_sources  WHERE user_id = p_user;
  DELETE FROM guard_pull_daily     WHERE user_id = p_user;
  DELETE FROM guard_insider_account_events WHERE user_id = p_user;
  DELETE FROM guard_watch_member_events WHERE user_id = p_user;

  -- 迁入时的旧口令哈希（00093 的清理触发器挂在 user_passwords 上，没有口令行的用户清不到）
  DELETE FROM user_legacy_passwords WHERE user_id = p_user;

  -- 分销（00147）：申请里有联系方式，分销商行有备注与品牌名
  DELETE FROM reseller_applications WHERE user_id = p_user;
  DELETE FROM resellers             WHERE user_id = p_user;


  -- 提现收款账号：只留占位（列有非空与长度检查）
  UPDATE withdrawals SET payout_sealed = '\x00'::bytea WHERE user_id = p_user;

  -- replica 期间外键不跑：核对没有任何外键还指着删掉的订阅、工单、工单消息（00202 起按 pg_constraint 逐条查，
  -- 以后新加的表不用再改这里；表名经 regclass 输出、列名经 %I，都取自系统目录，值经 USING 传）
  FOR v_fk IN
    SELECT c.conrelid::regclass AS tbl, c.confrelid::regclass AS ref, a.attname AS col
      FROM pg_constraint c
      JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
     WHERE c.contype = 'f' AND cardinality(c.conkey) = 1
       AND c.confrelid IN ('subscriptions'::regclass, 'tickets'::regclass, 'ticket_messages'::regclass)
       -- 上面刚按同一批 id 整批删过的表不再扫一遍（其中拉取日志、小时流量没有 subscription_id 索引，大库上一次全表扫要几百毫秒）
       AND c.conrelid NOT IN ('node_user_traffic_hourly'::regclass, 'node_usage_daily'::regclass, 'node_alive_ips'::regclass,
                              'subscription_usage_daily'::regclass, 'subscription_fetch_log'::regclass, 'quota_balances'::regclass,
                              'subscription_events'::regclass, 'traffic_reset_logs'::regclass, 'subscription_credentials'::regclass,
                              'guard_sub_rule_hits'::regclass, 'guard_sub_verdicts'::regclass,
                              'telegram_ticket_messages'::regclass, 'ticket_message_revisions'::regclass)
  LOOP
    IF v_fk.ref = 'subscriptions'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_drop;
    ELSIF v_fk.ref = 'tickets'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_tk;
    ELSE
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_msgs;
    END IF;
    IF v_hit THEN
      RAISE EXCEPTION '清除后 % 仍指向已删除的行，已整笔回滚', v_fk.tbl USING ERRCODE = 'integrity_constraint_violation';
    END IF;
  END LOOP;
  IF EXISTS (SELECT 1 FROM ticket_attachments a WHERE a.user_id = p_user) THEN
    RAISE EXCEPTION '清除后仍有数据指向已删除的行，已整笔回滚' USING ERRCODE = 'integrity_constraint_violation';
  END IF;

  RETURN v_counts;
END $$;
-- +goose StatementEnd

-- +goose Down
-- 两个函数逐字退回 00218 版，再删宽限表（表里的旧凭据随之失效，节点名单下次推送只剩主凭据）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION user_purge_counts(p_user uuid) RETURNS jsonb
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$
  WITH subs AS (SELECT id FROM subscriptions WHERE user_id = p_user),
       pinned AS (
         SELECT subscription_id AS id FROM orders WHERE user_id = p_user AND subscription_id IS NOT NULL
         UNION
         SELECT subscription_id FROM gift_card_redemptions WHERE user_id = p_user AND subscription_id IS NOT NULL
       ),
       tk AS (SELECT id FROM tickets WHERE user_id = p_user),
       uids AS (SELECT node_uid FROM subscriptions WHERE user_id = p_user),
       toks AS (SELECT encode(token_hash, 'hex') AS h FROM subscription_credentials WHERE subscription_id IN (SELECT id FROM subs))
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
                            + (SELECT count(*) FROM traffic_reset_logs WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM access_daily WHERE node_uid IN (SELECT node_uid FROM uids))
                            + (SELECT count(*) FROM access_packed_daily WHERE node_uid IN (SELECT node_uid FROM uids))
                            + (SELECT count(*) FROM audit_daily WHERE node_uid IN (SELECT node_uid FROM uids)),
    'subscription_credentials', (SELECT count(*) FROM subscription_credentials WHERE subscription_id IN (SELECT id FROM subs)),
    'notifications',          (SELECT count(*) FROM notification_inbox WHERE user_id = p_user)
                            + (SELECT count(*) FROM notification_events WHERE user_id = p_user)
                            + (SELECT count(*) FROM notification_deliveries WHERE user_id = p_user),
    'guard_records',          (SELECT count(*) FROM guard_cases WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_verdicts WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_rule_hits WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_login_sources WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_pull_daily WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_gateway_history WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_sub_rule_hits WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM guard_sub_verdicts WHERE subscription_id IN (SELECT id FROM subs))
                            + (SELECT count(*) FROM guard_insider_account_events WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_watch_member_events WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_events WHERE token_hash <> '' AND token_hash IN (SELECT h FROM toks)),
    'orders_kept',            (SELECT count(*) FROM orders WHERE user_id = p_user),
    'ledger_accounts_kept',   (SELECT count(*) FROM ledger_accounts WHERE owner_user_id = p_user),
    'commission_kept',        (SELECT count(*) FROM commission_entries WHERE referrer_user_id = p_user OR referee_user_id = p_user),
    'withdrawals_kept',       (SELECT count(*) FROM withdrawals WHERE user_id = p_user)
  );
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_user_data(p_user uuid) RETURNS jsonb
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_counts jsonb;
  v_subs   uuid[];
  v_pinned uuid[];
  v_drop   uuid[];
  v_tk     uuid[];
  v_msgs   uuid[];
  v_uids   bigint[];
  v_tokens text[];
  v_fk     record;
  v_hit    boolean;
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
  SELECT coalesce(array_agg(id), '{}') INTO v_msgs FROM ticket_messages WHERE ticket_id = ANY (v_tk);
  SELECT coalesce(array_agg(node_uid), '{}') INTO v_uids FROM subscriptions WHERE id = ANY (v_subs);
  -- 拦截记录只存令牌哈希（十六进制），要在删凭据之前取出来
  SELECT coalesce(array_agg(encode(token_hash, 'hex')), '{}') INTO v_tokens FROM subscription_credentials WHERE subscription_id = ANY (v_subs);

  -- 订阅名下的明细（保留的订阅行也清空明细）
  DELETE FROM node_user_traffic_hourly WHERE subscription_id = ANY (v_subs);
  DELETE FROM node_usage_daily         WHERE subscription_id = ANY (v_subs);
  DELETE FROM node_alive_ips           WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_usage_daily WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_fetch_log   WHERE subscription_id = ANY (v_subs);
  DELETE FROM quota_balances           WHERE subscription_id = ANY (v_subs);
  DELETE FROM subscription_events      WHERE subscription_id = ANY (v_subs);
  DELETE FROM traffic_reset_logs       WHERE subscription_id = ANY (v_subs);
  DELETE FROM guard_sub_rule_hits      WHERE subscription_id = ANY (v_subs);
  DELETE FROM guard_sub_verdicts       WHERE subscription_id = ANY (v_subs);
  DELETE FROM access_daily             WHERE node_uid = ANY (v_uids);
  DELETE FROM access_packed_daily      WHERE node_uid = ANY (v_uids);
  DELETE FROM audit_daily              WHERE node_uid = ANY (v_uids);
  DELETE FROM guard_events             WHERE token_hash <> '' AND token_hash = ANY (v_tokens);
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
  DELETE FROM ticket_message_revisions WHERE message_id = ANY (v_msgs);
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

  -- 网关历史包含用户来源与复核证据，彻底删除时同事务清除。
  DELETE FROM guard_gateway_history WHERE user_id = p_user;

  -- 防御
  DELETE FROM guard_case_snapshots WHERE case_id IN (SELECT id FROM guard_cases WHERE user_id = p_user);
  DELETE FROM guard_cases          WHERE user_id = p_user;
  DELETE FROM guard_verdicts       WHERE user_id = p_user;
  DELETE FROM guard_rule_hits      WHERE user_id = p_user;
  DELETE FROM guard_login_sources  WHERE user_id = p_user;
  DELETE FROM guard_pull_daily     WHERE user_id = p_user;
  DELETE FROM guard_insider_account_events WHERE user_id = p_user;
  DELETE FROM guard_watch_member_events WHERE user_id = p_user;

  -- 迁入时的旧口令哈希（00093 的清理触发器挂在 user_passwords 上，没有口令行的用户清不到）
  DELETE FROM user_legacy_passwords WHERE user_id = p_user;

  -- 分销（00147）：申请里有联系方式，分销商行有备注与品牌名
  DELETE FROM reseller_applications WHERE user_id = p_user;
  DELETE FROM resellers             WHERE user_id = p_user;


  -- 提现收款账号：只留占位（列有非空与长度检查）
  UPDATE withdrawals SET payout_sealed = '\x00'::bytea WHERE user_id = p_user;

  -- replica 期间外键不跑：核对没有任何外键还指着删掉的订阅、工单、工单消息（00202 起按 pg_constraint 逐条查，
  -- 以后新加的表不用再改这里；表名经 regclass 输出、列名经 %I，都取自系统目录，值经 USING 传）
  FOR v_fk IN
    SELECT c.conrelid::regclass AS tbl, c.confrelid::regclass AS ref, a.attname AS col
      FROM pg_constraint c
      JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
     WHERE c.contype = 'f' AND cardinality(c.conkey) = 1
       AND c.confrelid IN ('subscriptions'::regclass, 'tickets'::regclass, 'ticket_messages'::regclass)
       -- 上面刚按同一批 id 整批删过的表不再扫一遍（其中拉取日志、小时流量没有 subscription_id 索引，大库上一次全表扫要几百毫秒）
       AND c.conrelid NOT IN ('node_user_traffic_hourly'::regclass, 'node_usage_daily'::regclass, 'node_alive_ips'::regclass,
                              'subscription_usage_daily'::regclass, 'subscription_fetch_log'::regclass, 'quota_balances'::regclass,
                              'subscription_events'::regclass, 'traffic_reset_logs'::regclass, 'subscription_credentials'::regclass,
                              'guard_sub_rule_hits'::regclass, 'guard_sub_verdicts'::regclass,
                              'telegram_ticket_messages'::regclass, 'ticket_message_revisions'::regclass)
  LOOP
    IF v_fk.ref = 'subscriptions'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_drop;
    ELSIF v_fk.ref = 'tickets'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_tk;
    ELSE
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_msgs;
    END IF;
    IF v_hit THEN
      RAISE EXCEPTION '清除后 % 仍指向已删除的行，已整笔回滚', v_fk.tbl USING ERRCODE = 'integrity_constraint_violation';
    END IF;
  END LOOP;
  IF EXISTS (SELECT 1 FROM ticket_attachments a WHERE a.user_id = p_user) THEN
    RAISE EXCEPTION '清除后仍有数据指向已删除的行，已整笔回滚' USING ERRCODE = 'integrity_constraint_violation';
  END IF;

  RETURN v_counts;
END $$;
-- +goose StatementEnd

DROP TABLE subscription_proxy_graces;

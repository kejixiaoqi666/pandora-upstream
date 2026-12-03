-- +goose Up
-- 彻底删除用户与删除套餐的两个库函数补漏（P3.4 合并审查 B2、S4，2026-11-30）。属 identity（purge_user_data、user_purge_counts）、
-- catalog（purge_plan）、access（删掉 access_relay_backfill）。
-- 原号 00179，12-01 让给朋友生产库已应用的 00179_plan_max_conns.sql，顺延到 00200（M3）；12-02 又让出 00182、00183（朋友的链式规则勾选、
-- 独立节点流量），再顺延到 00202（Y1）。内容只改了这几行与函数体里注释的迁移号。
--   00180–00201 没有改过本迁移碰到的函数、触发器，也没有删改它引用的表与列（00200 删的 subscription_usage_daily.id 不在其中），挪后照常执行。
--
-- purge_user_data 在 session_replication_role = replica 下删行，外键级联不跑，漏删的表会留下悬空行：
--   - guard_sub_rule_hits、guard_sub_verdicts（00161）指着删掉的订阅：pg_restore --exit-on-error 在它们的外键上失败，备份恢复不了；
--   - ticket_message_revisions（00140）指着删掉的工单消息，里面是用户改过的工单正文；
--   - user_legacy_passwords（00093 的清理触发器挂在 user_passwords 上，没有口令行的用户清不到）、guard_insider_account_events（只追加，user_id 无外键）；
--   - access_daily、access_packed_daily 按订阅的 node_uid 记访问留证，经保留下来的订阅行还能对回用户；
--   - guard_events 只存订阅令牌的十六进制哈希，凭据删掉之前按哈希一起删。
-- registration_sessions 没有 user_id，只存明文邮箱；彻底删除先走注销，注销在 Go 里把 users.email 换成占位值，库函数里已对不上。
--   改成 users 上的触发器：账号状态变成 deleted（注销、彻底删除都经这一步）时，按旧邮箱删掉注册会话。已经注销的账号留下的行
--   由 identity 的保留期任务（7 天）清，不回填。registration_sessions 只存 7 天、没有邮箱索引，每次注销扫一遍这张小表。
-- 有意不删：legacy_orders（迁入的历史订单，与 orders 一样是账务留档，不含联系方式）；guard_events 已按令牌哈希删，另有保留期。
-- 末尾的悬空检查改成按 pg_constraint 查全部指向 subscriptions / tickets / ticket_messages 的外键。
-- purge_plan：公告与内容页的 target_plan_ids 没有外键，删了套餐会留下指向不存在套餐的 id；定向名单空了等于「所有人」，
--   所以不替人改名单，有引用就按 PL001 拒绝（catalog 已有的 ErrPlanInUse）。
-- 两个函数头的 SET statement_timeout 去掉：函数级的 SET 对已经在跑的语句不起作用，生效的始终是调用方连接的 15 秒，写着只会误导。
-- 同一迁移清掉已有的孤儿行（指着已删订阅的 guard_sub_*、指着已删消息的修订、已彻底删除用户的旧口令哈希与内鬼组记录）。
-- access_relay_backfill（00168）没有调用方，按「不留死代码」删掉。
--
-- 锁与耗时：CREATE OR REPLACE / DROP FUNCTION 只改目录；孤儿清理扫 guard_sub_rule_hits、guard_sub_verdicts、ticket_message_revisions
--   三张小表与两个按 user_id 的删除，与这三张表的行数成正比（风控与修订都是少量行），在事务里秒级以内。
-- 预检：SELECT count(*) FROM guard_sub_rule_hits h WHERE NOT EXISTS (SELECT 1 FROM subscriptions s WHERE s.id = h.subscription_id);
--       （有行说明以前彻底删除过用户，正是要清的）。
-- 失败回滚：整个迁移一个事务，失败整笔回滚，库停在上一版，函数仍是旧版；排查后重试。
-- 部署后照常重跑 panel/deploy/configure-app-role.sql（函数名与签名没变，登记不用改；CREATE OR REPLACE 保留原有授权）。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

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
                            + (SELECT count(*) FROM access_packed_daily WHERE node_uid IN (SELECT node_uid FROM uids)),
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_plan(p_plan uuid) RETURNS void
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
AS $$
DECLARE
  v_versions uuid[];
  v_prices   uuid[];
  v_fk       record;
  v_hit      boolean;
BEGIN
  IF p_plan IS NULL THEN
    RAISE EXCEPTION '套餐 id 不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  PERFORM 1 FROM plans WHERE id = p_plan FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION '套餐不存在' USING ERRCODE = 'no_data_found';
  END IF;
  IF EXISTS (SELECT 1 FROM settings WHERE key = 'signup.trial_plan_id' AND value #>> '{}' = p_plan::text) THEN
    RAISE EXCEPTION '套餐是注册试用套餐，不能删除' USING ERRCODE = 'PL002';
  END IF;

  -- 公告与内容页按套餐定向（数组列，没有外键）：定向名单空了等于「所有人」，所以不替人改名单，有引用就拒绝
  IF EXISTS (SELECT 1 FROM announcements WHERE p_plan = ANY (target_plan_ids)) THEN
    RAISE EXCEPTION '套餐已被 announcements 引用，不能删除' USING ERRCODE = 'PL001';
  END IF;
  IF EXISTS (SELECT 1 FROM content_pages WHERE target_plan_ids ? p_plan::text) THEN
    RAISE EXCEPTION '套餐已被 content_pages 引用，不能删除' USING ERRCODE = 'PL001';
  END IF;

  SELECT coalesce(array_agg(id), '{}') INTO v_versions FROM plan_versions WHERE plan_id = p_plan;
  SELECT coalesce(array_agg(id), '{}') INTO v_prices FROM prices WHERE plan_id = p_plan;

  -- 子表以外、指向套餐 / 版本 / 价格的每条外键：按被引用列是 id（本套餐的那些行）或 plan_id（本套餐）核对
  FOR v_fk IN
    SELECT c.conrelid::regclass AS tbl, c.confrelid::regclass AS ref, a.attname AS col, fa.attname AS refcol
      FROM pg_constraint c
      CROSS JOIN LATERAL unnest(c.conkey, c.confkey) AS k(src, dst)
      JOIN pg_attribute a  ON a.attrelid = c.conrelid AND a.attnum = k.src
      JOIN pg_attribute fa ON fa.attrelid = c.confrelid AND fa.attnum = k.dst
     WHERE c.contype = 'f'
       AND c.confrelid IN ('plans'::regclass, 'plan_versions'::regclass, 'prices'::regclass)
       AND c.conrelid NOT IN ('plans'::regclass, 'plan_versions'::regclass, 'prices'::regclass,
                              'quota_definitions'::regclass, 'entitlements'::regclass, 'plan_node_pools'::regclass,
                              'plan_visible_groups'::regclass, 'plan_boosts'::regclass)
       AND fa.attname IN ('id', 'plan_id')
  LOOP
    IF v_fk.refcol = 'plan_id' THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = $1)', v_fk.tbl, v_fk.col) INTO v_hit USING p_plan;
    ELSIF v_fk.ref = 'plans'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = $1)', v_fk.tbl, v_fk.col) INTO v_hit USING p_plan;
    ELSIF v_fk.ref = 'plan_versions'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_versions;
    ELSE
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_prices;
    END IF;
    IF v_hit THEN
      RAISE EXCEPTION '套餐已被 % 引用，不能删除', v_fk.tbl USING ERRCODE = 'PL001';
    END IF;
  END LOOP;

  DELETE FROM quota_definitions   WHERE plan_version_id = ANY (v_versions);
  DELETE FROM entitlements        WHERE plan_version_id = ANY (v_versions);
  DELETE FROM plan_node_pools     WHERE plan_id = p_plan;
  DELETE FROM plan_visible_groups WHERE plan_id = p_plan;
  DELETE FROM plan_boosts         WHERE plan_id = p_plan;
  DELETE FROM prices              WHERE plan_id = p_plan;
  DELETE FROM plans               WHERE id = p_plan;
  DELETE FROM plan_versions       WHERE plan_id = p_plan;
END $$;
-- +goose StatementEnd

-- 已有的孤儿行（以前彻底删除用户时漏下的）。几张表有只追加守卫或外键，以属主角色临时 replica 删。
SET LOCAL session_replication_role = replica;
DELETE FROM guard_sub_rule_hits h WHERE NOT EXISTS (SELECT 1 FROM subscriptions s WHERE s.id = h.subscription_id);
DELETE FROM guard_sub_verdicts v  WHERE NOT EXISTS (SELECT 1 FROM subscriptions s WHERE s.id = v.subscription_id);
DELETE FROM ticket_message_revisions r WHERE NOT EXISTS (SELECT 1 FROM ticket_messages m WHERE m.id = r.message_id);
DELETE FROM user_legacy_passwords WHERE user_id IN (SELECT purged_user_id FROM purged_identities);
DELETE FROM guard_insider_account_events WHERE user_id IN (SELECT purged_user_id FROM purged_identities);
SET LOCAL session_replication_role = origin;

DROP FUNCTION access_relay_backfill(date, integer, cidr[]);

-- 注销时删掉同邮箱的注册会话（identity 自己的表）。在调用方的事务里、以调用方（运行角色）身份执行，运行角色本就能删注册会话。
-- +goose StatementBegin
CREATE FUNCTION clear_registrations_on_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  DELETE FROM registration_sessions WHERE email = OLD.email;
  RETURN NULL;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER users_deleted_clear_registrations
  AFTER UPDATE OF status ON users
  FOR EACH ROW WHEN (NEW.status = 'deleted' AND OLD.status IS DISTINCT FROM 'deleted')
  EXECUTE FUNCTION clear_registrations_on_delete();

-- +goose Down
-- 函数逐字退回上一版（user_purge_counts、purge_user_data 取 00155，purge_plan 取 00175，access_relay_backfill 取 00168）。
-- 不可逆的部分：Up 清掉的孤儿行、注销时删掉的注册会话回不来（它们指着已经不存在的订阅、消息或已注销的用户，本就该删）。
SET LOCAL lock_timeout = '5s';

DROP TRIGGER users_deleted_clear_registrations ON users;
DROP FUNCTION clear_registrations_on_delete();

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
                            + (SELECT count(*) FROM guard_pull_daily WHERE user_id = p_user)
                            + (SELECT count(*) FROM guard_gateway_history WHERE user_id = p_user),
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

  -- 网关历史包含用户来源与复核证据，彻底删除时同事务清除。
  DELETE FROM guard_gateway_history WHERE user_id = p_user;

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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION purge_plan(p_plan uuid) RETURNS void
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
SET session_replication_role = replica
SET statement_timeout = '30s'
AS $$
DECLARE
  v_versions uuid[];
  v_prices   uuid[];
  v_fk       record;
  v_hit      boolean;
BEGIN
  IF p_plan IS NULL THEN
    RAISE EXCEPTION '套餐 id 不能为空' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  PERFORM 1 FROM plans WHERE id = p_plan FOR UPDATE;
  IF NOT FOUND THEN
    RAISE EXCEPTION '套餐不存在' USING ERRCODE = 'no_data_found';
  END IF;
  IF EXISTS (SELECT 1 FROM settings WHERE key = 'signup.trial_plan_id' AND value #>> '{}' = p_plan::text) THEN
    RAISE EXCEPTION '套餐是注册试用套餐，不能删除' USING ERRCODE = 'PL002';
  END IF;

  SELECT coalesce(array_agg(id), '{}') INTO v_versions FROM plan_versions WHERE plan_id = p_plan;
  SELECT coalesce(array_agg(id), '{}') INTO v_prices FROM prices WHERE plan_id = p_plan;

  -- 子表以外、指向套餐 / 版本 / 价格的每条外键：按被引用列是 id（本套餐的那些行）或 plan_id（本套餐）核对
  FOR v_fk IN
    SELECT c.conrelid::regclass AS tbl, c.confrelid::regclass AS ref, a.attname AS col, fa.attname AS refcol
      FROM pg_constraint c
      CROSS JOIN LATERAL unnest(c.conkey, c.confkey) AS k(src, dst)
      JOIN pg_attribute a  ON a.attrelid = c.conrelid AND a.attnum = k.src
      JOIN pg_attribute fa ON fa.attrelid = c.confrelid AND fa.attnum = k.dst
     WHERE c.contype = 'f'
       AND c.confrelid IN ('plans'::regclass, 'plan_versions'::regclass, 'prices'::regclass)
       AND c.conrelid NOT IN ('plans'::regclass, 'plan_versions'::regclass, 'prices'::regclass,
                              'quota_definitions'::regclass, 'entitlements'::regclass, 'plan_node_pools'::regclass,
                              'plan_visible_groups'::regclass, 'plan_boosts'::regclass)
       AND fa.attname IN ('id', 'plan_id')
  LOOP
    IF v_fk.refcol = 'plan_id' THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = $1)', v_fk.tbl, v_fk.col) INTO v_hit USING p_plan;
    ELSIF v_fk.ref = 'plans'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = $1)', v_fk.tbl, v_fk.col) INTO v_hit USING p_plan;
    ELSIF v_fk.ref = 'plan_versions'::regclass THEN
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_versions;
    ELSE
      EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = ANY ($1))', v_fk.tbl, v_fk.col) INTO v_hit USING v_prices;
    END IF;
    IF v_hit THEN
      RAISE EXCEPTION '套餐已被 % 引用，不能删除', v_fk.tbl USING ERRCODE = 'PL001';
    END IF;
  END LOOP;

  DELETE FROM quota_definitions   WHERE plan_version_id = ANY (v_versions);
  DELETE FROM entitlements        WHERE plan_version_id = ANY (v_versions);
  DELETE FROM plan_node_pools     WHERE plan_id = p_plan;
  DELETE FROM plan_visible_groups WHERE plan_id = p_plan;
  DELETE FROM plan_boosts         WHERE plan_id = p_plan;
  DELETE FROM prices              WHERE plan_id = p_plan;
  DELETE FROM plans               WHERE id = p_plan;
  DELETE FROM plan_versions       WHERE plan_id = p_plan;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION access_relay_backfill(p_day date, p_min_users integer DEFAULT 20, p_own cidr[] DEFAULT '{}')
RETURNS bigint
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  merged bigint;
BEGIN
  CREATE TEMP TABLE relay_rows ON COMMIT DROP AS
    SELECT d.*, o.server_id
      FROM access_daily d JOIN access_origins o ON o.id = d.origin_id
     WHERE d.day = p_day AND d.src <> '0.0.0.0'::inet
       AND d.src IN (SELECT src FROM access_daily
                      WHERE day = p_day AND src <> '0.0.0.0'::inet
                      GROUP BY src
                     HAVING count(DISTINCT node_uid) >= p_min_users OR src <<= ANY (p_own));

  -- 1) 中转 IP 记录：每（日、服务器、IP）一行；分钟取并集
  INSERT INTO access_relay_daily (day, server_id, src, conns, fail, first_at, last_at, minutes)
  SELECT g.day, g.server_id, g.src, g.conns, g.fail, g.first_at, g.last_at, COALESCE(m.minutes, ''::bytea)
    FROM (SELECT day, server_id, src, sum(conns) AS conns, sum(fail) AS fail, min(first_at) AS first_at, max(last_at) AS last_at
            FROM relay_rows GROUP BY day, server_id, src) g
    LEFT JOIN (SELECT server_id, src, string_agg(mm, ''::bytea ORDER BY mm) AS minutes
                 FROM (SELECT DISTINCT r.server_id, r.src, substring(r.minutes FROM i FOR 2) AS mm
                         FROM relay_rows r CROSS JOIN LATERAL generate_series(1, octet_length(r.minutes), 2) AS i) u
                GROUP BY server_id, src) m USING (server_id, src)
  ON CONFLICT (day, server_id, src) DO UPDATE SET
    conns = access_relay_daily.conns + EXCLUDED.conns,
    fail = access_relay_daily.fail + EXCLUDED.fail,
    first_at = LEAST(access_relay_daily.first_at, EXCLUDED.first_at),
    last_at = GREATEST(access_relay_daily.last_at, EXCLUDED.last_at),
    minutes = access_minutes_union(access_relay_daily.minutes, EXCLUDED.minutes);

  -- 2) 来源并成占位地址 0.0.0.0：原行按（账号、入站、目标、端口、协议）聚合，与已有占位行累加
  INSERT INTO access_daily (first_at, last_at, node_uid, conns, fail, day, origin_id, port, udp, src, dst, minutes)
  SELECT g.first_at, g.last_at, g.node_uid, g.conns, g.fail, g.day, g.origin_id, g.port, g.udp, '0.0.0.0'::inet, g.dst, COALESCE(m.minutes, ''::bytea)
    FROM (SELECT node_uid, day, origin_id, port, udp, dst, sum(conns) AS conns, sum(fail) AS fail, min(first_at) AS first_at, max(last_at) AS last_at
            FROM relay_rows GROUP BY node_uid, day, origin_id, port, udp, dst) g
    LEFT JOIN (SELECT node_uid, origin_id, port, udp, dst, string_agg(mm, ''::bytea ORDER BY mm) AS minutes
                 FROM (SELECT DISTINCT r.node_uid, r.origin_id, r.port, r.udp, r.dst, substring(r.minutes FROM i FOR 2) AS mm
                         FROM relay_rows r CROSS JOIN LATERAL generate_series(1, octet_length(r.minutes), 2) AS i) u
                GROUP BY node_uid, origin_id, port, udp, dst) m USING (node_uid, origin_id, port, udp, dst)
  ON CONFLICT (node_uid, day, origin_id, src, dst, port, udp) DO UPDATE SET
    conns = access_daily.conns + EXCLUDED.conns,
    fail = access_daily.fail + EXCLUDED.fail,
    first_at = LEAST(access_daily.first_at, EXCLUDED.first_at),
    last_at = GREATEST(access_daily.last_at, EXCLUDED.last_at),
    minutes = access_minutes_union(access_daily.minutes, EXCLUDED.minutes);

  DELETE FROM access_daily d USING relay_rows r
   WHERE d.node_uid = r.node_uid AND d.day = r.day AND d.origin_id = r.origin_id AND d.src = r.src
     AND d.dst = r.dst AND d.port = r.port AND d.udp = r.udp;
  GET DIAGNOSTICS merged = ROW_COUNT;
  DROP TABLE relay_rows;
  RETURN merged;
END
$$;
-- +goose StatementEnd

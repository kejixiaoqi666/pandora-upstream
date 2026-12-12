-- 迁移跑完之后，以 PostgreSQL 超级用户在库 pandora 里执行，收敛运行角色 pandora_app 的权限。
-- 可重复执行，结果相同。安装器在 pandora migrate up 之后经 bootstrap.sh grants 调用。
--
-- 不使用 ALTER DEFAULT PRIVILEGES：新表、新序列的权限依赖每次迁移之后重跑本脚本
--（安装与升级都如此）。未授予前运行角色拿不到权限，属于失败即关。
\set ON_ERROR_STOP on

BEGIN;

-- 1. 守卫：超级用户、角色与库属主
DO $$
BEGIN
  IF NOT (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN
    RAISE EXCEPTION 'configure-app-role.sql 必须以超级用户执行';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'pandora_owner') THEN
    RAISE EXCEPTION '缺少角色 pandora_owner，先跑 bootstrap.sh roles';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'pandora_app') THEN
    RAISE EXCEPTION '缺少角色 pandora_app，先跑 bootstrap.sh roles';
  END IF;
  IF EXISTS (
    SELECT 1
      FROM pg_catalog.pg_auth_members AS m
      JOIN pg_catalog.pg_roles AS r ON r.oid = m.roleid OR r.oid = m.member
     WHERE r.rolname = 'pandora_app'
  ) THEN
    RAISE EXCEPTION 'pandora_app 不许有任何角色成员关系，请先显式 REVOKE';
  END IF;
  IF pg_catalog.pg_get_userbyid((SELECT datdba FROM pg_catalog.pg_database WHERE datname = current_database()))
     <> 'pandora_owner' THEN
    RAISE EXCEPTION '当前库的属主必须是 pandora_owner';
  END IF;
END $$;

-- 2. 角色属性收敛（与 bootstrap.sh roles 一致，防止手改）
ALTER ROLE pandora_app NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
ALTER ROLE pandora_owner NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;

-- 3. 运行角色在本库内的查询守卫（按库设置，避免同集群上别的库被波及）
DO $$
DECLARE
  v_database name := pg_catalog.current_database();
BEGIN
  EXECUTE pg_catalog.format(
    'ALTER ROLE pandora_app IN DATABASE %I SET search_path TO pg_catalog, public, pg_temp',
    v_database
  );
  -- jit = off：PG18 默认 jit=on，带逐行子计划的查询编译时间常超过执行时间；
  -- postgresql-pandora.conf 也在实例级关 JIT，这里再钉住运行角色，防止托管库改回 on。
  EXECUTE pg_catalog.format(
    'ALTER ROLE pandora_app IN DATABASE %I SET jit = off', v_database
  );
  -- statement_timeout = 15s：单条语句超过 15 秒请求已无望返回；低于 nginx 常见 20s 读超时，
  -- 也低于 pandora serve 的 25 秒请求超时，便于网关干净取消而不是空烧 CPU。锁等待也计入。
  -- 迁移、备份、运维 psql 用超级用户，不受此限制。
  EXECUTE pg_catalog.format(
    'ALTER ROLE pandora_app IN DATABASE %I SET statement_timeout = %L', v_database, '15s'
  );
END $$;

-- 4. 库与 schema：运行角色只能 CONNECT + USAGE，不能 CREATE / TEMPORARY
DO $$
DECLARE
  v_database name := pg_catalog.current_database();
BEGIN
  EXECUTE pg_catalog.format('REVOKE ALL ON DATABASE %I FROM PUBLIC', v_database);
  EXECUTE pg_catalog.format('GRANT CONNECT ON DATABASE %I TO pandora_app', v_database);
  REVOKE ALL ON SCHEMA public FROM PUBLIC;
  REVOKE ALL ON SCHEMA public FROM pandora_app;
  GRANT USAGE ON SCHEMA public TO pandora_app;
END $$;

-- 5. 运行角色不得拥有任何对象
DO $$
DECLARE
  r record;
BEGIN
  FOR r IN
    SELECT format('%I.%I', n.nspname, c.relname) AS obj
      FROM pg_catalog.pg_class c
      JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
      JOIN pg_catalog.pg_roles o ON o.oid = c.relowner
     WHERE o.rolname = 'pandora_app'
       AND n.nspname NOT IN ('pg_catalog', 'information_schema')
       AND c.relkind IN ('r', 'i', 'S', 'v', 'm', 'c', 'f', 'p')
  LOOP
    RAISE EXCEPTION 'pandora_app 不得为对象属主：%', r.obj;
  END LOOP;

  FOR r IN
    SELECT format('%I.%I(%s)', n.nspname, p.proname,
                   pg_catalog.pg_get_function_identity_arguments(p.oid)) AS obj
      FROM pg_catalog.pg_proc p
      JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
      JOIN pg_catalog.pg_roles o ON o.oid = p.proowner
     WHERE o.rolname = 'pandora_app'
       AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  LOOP
    RAISE EXCEPTION 'pandora_app 不得为对象属主：%', r.obj;
  END LOOP;

  FOR r IN
    SELECT format('schema %I', n.nspname) AS obj
      FROM pg_catalog.pg_namespace n
      JOIN pg_catalog.pg_roles o ON o.oid = n.nspowner
     WHERE o.rolname = 'pandora_app'
       AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
  LOOP
    RAISE EXCEPTION 'pandora_app 不得为对象属主：%', r.obj;
  END LOOP;

  FOR r IN
    SELECT format('%I.%I', n.nspname, t.typname) AS obj
      FROM pg_catalog.pg_type t
      JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
      JOIN pg_catalog.pg_roles o ON o.oid = t.typowner
     WHERE o.rolname = 'pandora_app'
       AND n.nspname NOT IN ('pg_catalog', 'information_schema')
       AND t.typtype IN ('b', 'c', 'd', 'e', 'r')
  LOOP
    RAISE EXCEPTION 'pandora_app 不得为对象属主：%', r.obj;
  END LOOP;
END $$;

-- 6. 表：先收回再授予 DML；迁移版本表不给运行角色
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM pandora_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO pandora_app;
DO $$
BEGIN
  IF to_regclass('public.goose_db_version') IS NOT NULL THEN
    REVOKE ALL ON public.goose_db_version FROM pandora_app;
  END IF;
END $$;

-- 7. 只追加表：按 deny_mutation / deny_delete 触发器自动收回 UPDATE / DELETE
DO $$
DECLARE
  r record;
  v_schema text;
  v_table text;
BEGIN
  FOR r IN
    SELECT n.nspname AS schema_name,
           c.relname AS table_name,
           p.proname AS func_name,
           t.tgtype
      FROM pg_catalog.pg_trigger t
      JOIN pg_catalog.pg_proc p ON p.oid = t.tgfoid
      JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
      JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
     WHERE n.nspname = 'public'
       AND NOT t.tgisinternal
       AND p.proname IN ('deny_mutation', 'deny_delete')
  LOOP
    v_schema := r.schema_name;
    v_table := r.table_name;
    IF r.func_name IN ('deny_mutation', 'deny_delete') AND (r.tgtype & 8) <> 0 THEN
      EXECUTE format('REVOKE DELETE ON %I.%I FROM pandora_app', v_schema, v_table);
    END IF;
    IF r.func_name = 'deny_mutation' AND (r.tgtype & 16) <> 0 THEN
      EXECUTE format('REVOKE UPDATE ON %I.%I FROM pandora_app', v_schema, v_table);
    END IF;
  END LOOP;
END $$;

-- 8. 序列
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM pandora_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO pandora_app;

-- 9. 保留期清理函数（SECURITY DEFINER）与未登记 DEFiner 失败即关
DO $$
DECLARE
  v_sig text;
  v_required constant text[] := ARRAY[
    'purge_audit_events(timestamptz, integer)',
    'purge_unverified_payment_events(timestamptz, integer)',
    'purge_subscription_fetch_log(timestamptz, integer)',
    'purge_node_traffic_reports(timestamptz, integer)',
    'purge_node_traffic_report_keys(timestamptz, integer)',
    'purge_node_metrics(timestamptz, integer)',
    'thin_node_metrics(timestamptz, timestamptz, integer)',
    'trim_node_traffic_reports(timestamptz, timestamptz, integer)',
    'purge_user_data(uuid)',
    'purge_plan(uuid)',
    'rollback_guard_gateway_history(uuid)',
    'purge_audit_session_events(timestamptz, integer)',
    'purge_guard_gateway_history(timestamptz, integer)',
    'purge_audit_reports(timestamptz, integer)',
    'purge_audit_daily(timestamptz, integer)'
  ];
  v_fn record;
BEGIN
  FOREACH v_sig IN ARRAY v_required LOOP
    IF to_regprocedure('public.' || v_sig) IS NULL THEN
      RAISE EXCEPTION '缺少保留期清理函数 public.%，请先 pandora migrate up', v_sig;
    END IF;
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.%s TO pandora_app', v_sig);
  END LOOP;

  FOR v_fn IN
    SELECT n.nspname, p.proname,
           pg_catalog.pg_get_function_identity_arguments(p.oid) AS args
      FROM pg_catalog.pg_proc p
      JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
     WHERE n.nspname = 'public'
       AND p.prosecdef
  LOOP
    IF NOT (
      v_fn.proname = 'purge_audit_events'
      OR v_fn.proname = 'purge_unverified_payment_events'
      OR v_fn.proname = 'purge_subscription_fetch_log'
      OR v_fn.proname = 'purge_node_traffic_reports'
      OR v_fn.proname = 'purge_node_traffic_report_keys'
      OR v_fn.proname = 'purge_node_metrics'
      OR v_fn.proname = 'thin_node_metrics'
      OR v_fn.proname = 'trim_node_traffic_reports'
      OR v_fn.proname = 'purge_user_data'
      OR v_fn.proname = 'purge_plan'
      OR v_fn.proname = 'rollback_guard_gateway_history'
      OR v_fn.proname = 'purge_audit_session_events'
      OR v_fn.proname = 'purge_guard_gateway_history'
      OR v_fn.proname = 'purge_audit_reports'
      OR v_fn.proname = 'purge_audit_daily'
    ) THEN
      RAISE EXCEPTION '发现没登记的 SECURITY DEFINER 函数 %.%(%)，在 configure-app-role.sql 里核对后登记',
        v_fn.nspname, v_fn.proname, v_fn.args;
    END IF;
  END LOOP;
END $$;

-- 10. 巡检只读：install.sh 建的系统账号 pandora-ro 经本机套接字 peer 认证登录同名角色（没有口令，127.0.0.1 的 scram 登不上），
-- 继承不登录的 pandora_readonly；列权限只授给 pandora_readonly，所以备份里出现的被授权者只是它（restore-postgres.sh 的白名单）。
-- 只给 prod-ops 的 check.sh、ticket.sh 与 error-groups.sh 用到的列：servers 的地址、nodes 的协议配置这类列不给。
-- 列不存在就跳过：以后迁移改了列名，巡检那条查询报错，不拦升级。每次先收回再授予；登录角色自己什么权限都不留。
DO $$
DECLARE
  v_database name := pg_catalog.current_database();
  r record;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'pandora_readonly') THEN
    CREATE ROLE pandora_readonly;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'pandora-ro') THEN
    CREATE ROLE "pandora-ro";
  END IF;
  ALTER ROLE pandora_readonly NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
  ALTER ROLE "pandora-ro" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS INHERIT
    CONNECTION LIMIT 3 PASSWORD NULL;
  -- 成员关系只许 pandora-ro → pandora_readonly 这一条
  IF EXISTS (
    SELECT 1
      FROM pg_catalog.pg_auth_members AS m
      JOIN pg_catalog.pg_roles AS g ON g.oid = m.roleid
      JOIN pg_catalog.pg_roles AS u ON u.oid = m.member
     WHERE (u.rolname IN ('pandora-ro', 'pandora_readonly') OR g.rolname IN ('pandora-ro', 'pandora_readonly'))
       AND NOT (u.rolname = 'pandora-ro' AND g.rolname = 'pandora_readonly')
  ) THEN
    RAISE EXCEPTION 'pandora-ro / pandora_readonly 有多余的角色成员关系，请先显式 REVOKE';
  END IF;
  GRANT pandora_readonly TO "pandora-ro" WITH INHERIT TRUE, SET FALSE;
  EXECUTE pg_catalog.format(
    'ALTER ROLE %I IN DATABASE %I SET default_transaction_read_only = on', 'pandora-ro', v_database);
  EXECUTE pg_catalog.format(
    'ALTER ROLE %I IN DATABASE %I SET statement_timeout = %L', 'pandora-ro', v_database, '10s');
  EXECUTE pg_catalog.format(
    'ALTER ROLE %I IN DATABASE %I SET search_path TO pg_catalog, public, pg_temp', 'pandora-ro', v_database);
  EXECUTE pg_catalog.format('GRANT CONNECT ON DATABASE %I TO %I', v_database, 'pandora-ro');
  -- 集群自带的管理库与模板库缺省对 PUBLIC 开放连接：巡检账号连上去就能建临时表、大对象（template1 里的还会复制进之后
  -- 新建的库）。收回 PUBLIC 的 CONNECT；连它们的只有超级用户（安装器、备份恢复脚本），不受影响，面板只连本库
  REVOKE CONNECT ON DATABASE postgres, template1 FROM PUBLIC;
  GRANT USAGE ON SCHEMA public TO pandora_readonly;
  -- 只读事务只是登录缺省（会话里能 SET 回去），真正挡写的是权限：表、序列、schema、临时表都没给，剩下 PG 缺省给 PUBLIC 的
  -- 大对象创建入口，在本库收回（面板不用大对象；超级用户的备份恢复不受影响）
  REVOKE EXECUTE ON FUNCTION pg_catalog.lo_creat(integer), pg_catalog.lo_create(oid),
    pg_catalog.lo_from_bytea(oid, bytea) FROM PUBLIC;
  -- 表级收回连带收回列级权限
  REVOKE ALL ON ALL TABLES IN SCHEMA public FROM pandora_readonly, "pandora-ro";
  REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM pandora_readonly, "pandora-ro";
  FOR r IN
    SELECT c.relname, string_agg(pg_catalog.quote_ident(a.attname), ', ' ORDER BY a.attnum) AS cols
      FROM (VALUES
              ('goose_db_version', 'version_id'), ('goose_db_version', 'is_applied'), ('goose_db_version', 'tstamp'),
              ('integrity_checks', 'code'), ('integrity_checks', 'count'), ('integrity_checks', 'failing_since'),
              ('servers', 'id'), ('servers', 'name'), ('servers', 'status'), ('servers', 'agent_version'),
              ('servers', 'last_heartbeat_at'), ('servers', 'deleted_at'),
              ('nodes', 'server_id'), ('nodes', 'serving_status'), ('nodes', 'runtime_status'),
              ('nodes', 'runtime_reason'), ('nodes', 'runtime_state_at'), ('nodes', 'deleted_at'),
              -- 工单只读（xiaobai 12-11 定「运维开放工单读取」）：prod-ops ticket.sh 读一张工单的正文、图片与它涉及的账号、
              -- 订阅、订单，error-groups.sh 把新工单列进报错分组。不给：用户的显示名与后台备注、订阅的连接凭据
              --（proxy_uuid、subscription_credentials）、账本与余额、支付流水
              ('tickets', 'id'), ('tickets', 'ticket_no'), ('tickets', 'user_id'), ('tickets', 'subject'),
              ('tickets', 'category'), ('tickets', 'priority'), ('tickets', 'status'),
              ('tickets', 'related_order_id'), ('tickets', 'related_order_no'), ('tickets', 'first_responded_at'),
              ('tickets', 'resolved_at'), ('tickets', 'closed_at'), ('tickets', 'closed_reason'),
              ('tickets', 'closed_note'), ('tickets', 'created_at'), ('tickets', 'updated_at'),
              ('ticket_messages', 'id'), ('ticket_messages', 'ticket_id'), ('ticket_messages', 'author_kind'),
              ('ticket_messages', 'body'), ('ticket_messages', 'created_at'),
              ('ticket_message_revisions', 'message_id'), ('ticket_message_revisions', 'body'),
              ('ticket_message_revisions', 'withdrawn'), ('ticket_message_revisions', 'version'),
              ('ticket_message_revisions', 'updated_at'),
              ('ticket_attachments', 'id'), ('ticket_attachments', 'ticket_id'), ('ticket_attachments', 'message_id'),
              ('ticket_attachments', 'mime'), ('ticket_attachments', 'width'), ('ticket_attachments', 'height'),
              ('ticket_attachments', 'byte_size'), ('ticket_attachments', 'created_at'),
              ('ticket_attachment_blobs', 'attachment_id'), ('ticket_attachment_blobs', 'data'),
              ('users', 'id'), ('users', 'email'), ('users', 'status'), ('users', 'email_verified_at'),
              ('users', 'last_login_at'), ('users', 'created_at'), ('users', 'deleted_at'),
              ('subscriptions', 'id'), ('subscriptions', 'user_id'), ('subscriptions', 'plan_id'),
              ('subscriptions', 'status'), ('subscriptions', 'current_period_start'),
              ('subscriptions', 'current_period_end'), ('subscriptions', 'renewal_closed_at'),
              ('subscriptions', 'permanent'), ('subscriptions', 'reseller'), ('subscriptions', 'activation_pending'),
              ('subscriptions', 'paused_at'), ('subscriptions', 'paused_by'), ('subscriptions', 'source_order_id'),
              ('subscriptions', 'traffic_limit_override'), ('subscriptions', 'traffic_unlimited_override'),
              ('subscriptions', 'created_at'), ('subscriptions', 'updated_at'),
              ('plans', 'id'), ('plans', 'code'), ('plans', 'name'), ('plans', 'kind'), ('plans', 'status'),
              ('plans', 'allow_new_purchase'), ('plans', 'allow_renewal'), ('plans', 'allow_upgrade'),
              ('plans', 'deleted_at'),
              ('orders', 'id'), ('orders', 'order_no'), ('orders', 'user_id'), ('orders', 'kind'), ('orders', 'status'),
              ('orders', 'total_amount'), ('orders', 'balance_applied'), ('orders', 'payable_amount'),
              ('orders', 'paid_amount'), ('orders', 'subscription_id'), ('orders', 'channel'),
              ('orders', 'expires_at'), ('orders', 'paid_at'), ('orders', 'fulfilled_at'),
              ('orders', 'cancelled_at'), ('orders', 'expired_at'), ('orders', 'cancel_reason'),
              ('orders', 'created_at')
           ) AS w(tbl, col)
      JOIN pg_catalog.pg_class c ON c.relname = w.tbl AND c.relkind IN ('r', 'p')
      JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public'
      JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attname = w.col AND a.attnum > 0 AND NOT a.attisdropped
     GROUP BY c.relname
  LOOP
    EXECUTE pg_catalog.format('GRANT SELECT (%s) ON public.%I TO pandora_readonly', r.cols, r.relname);
  END LOOP;
END $$;

COMMIT;

-- Scale performance seed for pandora_agy_perf:
-- 50,000 users, 500 nodes, 50,000 subscriptions/orders, 10,000 tickets, 1,400,000 traffic/fetch rows.
\set ON_ERROR_STOP on
BEGIN;

-- Disable triggers temporarily only where needed for speed, or keep normal constraints verified:
INSERT INTO node_pools (id, code, name, created_at, updated_at)
SELECT gen_random_uuid(), 'perf-pool-' || g, 'perf-pool-' || g, now(), now()
FROM generate_series(1, 10) AS g;

WITH p AS (
  SELECT id, row_number() OVER (ORDER BY name) AS rn FROM node_pools WHERE name LIKE 'perf-pool-%'
)
INSERT INTO servers (id, name, status, role, public_ipv4, region_code, capacity_nodes, last_heartbeat_at, created_at, updated_at)
SELECT gen_random_uuid(), 'perf-srv-' || g, 'ready', 'landing',
       ('198.51.100.' || (1 + ((g - 1) % 250)))::inet,
       'JP', 64, now(), now(), now()
FROM generate_series(1, 50) AS g;

WITH srvs AS (
  SELECT id, row_number() OVER (ORDER BY name) AS rn FROM servers WHERE name LIKE 'perf-srv-%'
)
INSERT INTO nodes (
  id, node_no, server_id, name, display_name, country_code, serving_status, node_type,
  server_host, server_port, listen_l4, protocol_config, protocol_schema_version,
  traffic_rate, sort_order, row_version, applied_config_sha256, applied_config_at,
  created_at, updated_at
)
SELECT gen_random_uuid(),
       100000 + g,
       (SELECT id FROM srvs WHERE rn = 1 + ((g - 1) % 50)),
       'perf-node-' || g,
       'Perf Node ' || g,
       'JP', 'active', 'shadowsocks',
       '198.51.100.' || (1 + ((g - 1) % 250)),
       20000 + g,
       'tcp+udp',
       '{"method":"aes-128-gcm"}'::jsonb,
       1,
       1.0, g, 1,
       encode(sha256(('perf-cfg-' || g)::bytea), 'hex'),
       now(),
       now(), now()
FROM generate_series(1, 500) AS g;

-- Fix applied_config_sha256 must be 64 lowercase hex chars when applied_config_at is non-null (or both null).
-- Let's make sure node_pool_members links all 500 nodes into the 10 pools (50 nodes per pool).
WITH nds AS (
  SELECT id, row_number() OVER (ORDER BY node_no) AS rn FROM nodes WHERE name LIKE 'perf-node-%'
),
pls AS (
  SELECT id, row_number() OVER (ORDER BY name) AS rn FROM node_pools WHERE name LIKE 'perf-pool-%'
)
INSERT INTO node_pool_members (pool_id, node_id)
SELECT pls.id, nds.id
FROM nds
JOIN pls ON pls.rn = 1 + ((nds.rn - 1) % 10);

INSERT INTO plans (id, code, name, description, status, visibility, allow_new_purchase, allow_renewal, allow_upgrade, kind, traffic_reset, sort_order, created_at, updated_at)
SELECT gen_random_uuid(), 'perf-plan-' || g, 'Perf Plan ' || g, 'Perf plan desc', 'draft', 'public', true, true, true, 'subscription', 'month', g, now(), now()
FROM generate_series(1, 10) AS g;

INSERT INTO plan_versions (id, plan_id, version, status, max_devices, created_at)
SELECT gen_random_uuid(), id, 1, 'draft', 5, now()
FROM plans WHERE code LIKE 'perf-plan-%';

WITH p AS (SELECT id, row_number() OVER (ORDER BY code) AS rn FROM plans WHERE code LIKE 'perf-plan-%'),
     pls AS (SELECT id, row_number() OVER (ORDER BY name) AS rn FROM node_pools WHERE name LIKE 'perf-pool-%')
INSERT INTO plan_node_pools (plan_id, pool_id)
SELECT p.id, pls.id FROM p JOIN pls ON pls.rn = p.rn;

UPDATE plan_versions SET status = 'published', frozen_at = now()
WHERE plan_id IN (SELECT id FROM plans WHERE code LIKE 'perf-plan-%');

UPDATE plans p
SET status = 'active', current_version_id = pv.id
FROM plan_versions pv
WHERE pv.plan_id = p.id AND p.code LIKE 'perf-plan-%';

-- 50,000 users
INSERT INTO users (id, email, email_verified_at, display_name, status, last_login_at, created_at, updated_at)
SELECT gen_random_uuid(),
       'perfuser-' || g || '@' || (ARRAY['example.test','mail.example.test','corp.example.test'])[1 + (g % 3)],
       CASE WHEN g % 5 <> 0 THEN now() - (g % 365) * interval '1 day' END,
       'User ' || g,
       'active',
       CASE WHEN g % 7 <> 0 THEN now() - (g % 30) * interval '1 hour' END,
       now() - (g % 365) * interval '1 day',
       now()
FROM generate_series(1, 50000) AS g;

-- 50,000 active subscriptions + credentials + quota_balances
CREATE TEMP TABLE tmp_users AS
SELECT id, row_number() OVER (ORDER BY email) AS rn FROM users WHERE email::text LIKE 'perfuser-%';

CREATE TEMP TABLE tmp_plans AS
SELECT p.id AS plan_id, p.current_version_id AS version_id, row_number() OVER (ORDER BY p.code) AS rn
FROM plans p WHERE p.code LIKE 'perf-plan-%';

INSERT INTO subscriptions (
  id, user_id, plan_id, plan_version_id, status,
  current_period_start, current_period_end,
  snapshot_amount, snapshot_interval, snapshot_interval_count,
  device_limit, proxy_uuid, node_uid, created_at, updated_at
)
SELECT gen_random_uuid(),
       u.id,
       tp.plan_id,
       tp.version_id,
       'active',
       date_trunc('hour', now()) - interval '15 days',
       date_trunc('hour', now()) + interval '15 days',
       29.90, 'month', 1, 5,
       gen_random_uuid(),
       100000 + u.rn,
       now() - (u.rn % 90) * interval '1 day',
       now()
FROM tmp_users u
JOIN tmp_plans tp ON tp.rn = 1 + ((u.rn - 1) % 10);

INSERT INTO subscription_credentials (
  id, subscription_id, user_id, token_hash, token_prefix, token_encrypted,
  status, fetch_count, last_fetched_at, created_at
)
SELECT gen_random_uuid(),
       s.id, s.user_id,
       sha256(('perf-token-' || s.node_uid)::bytea),
       'p' || lpad(s.node_uid::text, 10, '0'),
       '\x01020304'::bytea,
       'active',
       (s.node_uid % 50),
       now() - (s.node_uid % 24) * interval '1 hour',
       s.created_at
FROM subscriptions s;

INSERT INTO quota_balances (
  id, subscription_id, metric, period, period_start, period_end,
  limit_value, consumed, bonus_value, created_at, updated_at
)
SELECT gen_random_uuid(),
       s.id, 'traffic.bytes', 'cycle',
       s.current_period_start, s.current_period_end,
       107374182400, (s.node_uid % 50) * 1073741824, 0,
       s.created_at, now()
FROM subscriptions s;

-- 50,000 orders
INSERT INTO orders (
  id, order_no, user_id, kind, status,
  subtotal_amount, discount_amount, proration_credit_amount, waived_amount,
  total_amount, balance_applied, payable_amount, paid_amount,
  subscription_id, state_version, expires_at, paid_at, fulfilled_at,
  channel, extend_days, created_at, updated_at
)
SELECT gen_random_uuid(),
       'ORD-PERF-' || lpad(u.rn::text, 8, '0'),
       u.id,
       'new',
       'fulfilled',
       29.90, 0, 0, 0,
       29.90, 0, 29.90, 29.90,
       s.id,
       1,
       s.created_at + interval '1 hour',
       s.created_at,
       s.created_at,
       'retail',
       0,
       s.created_at,
       now()
FROM tmp_users u
JOIN subscriptions s ON s.user_id = u.id;

-- 10,000 tickets + 30,000 ticket_messages
INSERT INTO tickets (
  id, ticket_no, user_id, subject, category, priority, status,
  sla_first_response_due, sla_resolution_due,
  resolved_at, closed_at, closed_reason, created_at, updated_at
)
SELECT gen_random_uuid(),
       'TK20261207-' || translate(upper(substr(md5(u.rn::text), 1, 8)), '0189', 'QRST'),
       u.id,
       'Perf ticket subject #' || u.rn,
       (ARRAY['connect','slow','billing','traffic','other'])[1 + (u.rn % 5)],
       (ARRAY['low','normal','high','urgent'])[1 + (u.rn % 4)],
       CASE WHEN u.rn % 3 = 0 THEN 'resolved' ELSE 'open' END,
       now() + interval '4 hours',
       now() + interval '24 hours',
       CASE WHEN u.rn % 3 = 0 THEN now() END,
       CASE WHEN u.rn % 3 = 0 THEN now() END,
       CASE WHEN u.rn % 3 = 0 THEN 'agent_closed' END,
       now() - (u.rn % 30) * interval '1 day',
       now()
FROM tmp_users u
WHERE u.rn <= 10000;

INSERT INTO ticket_messages (id, ticket_id, author_id, author_kind, body, created_at)
SELECT gen_random_uuid(), t.id, t.user_id, 'user', 'Ticket message #' || m || ' for ' || t.ticket_no, t.created_at + m * interval '1 minute'
FROM tickets t
CROSS JOIN generate_series(1, 3) AS m;

-- 100,000 node_traffic_hourly (500 nodes x 200 hours)
WITH nds AS (SELECT id FROM nodes WHERE name LIKE 'perf-node-%'),
     hrs AS (SELECT date_trunc('hour', now()) - (h * interval '1 hour') AS hr FROM generate_series(1, 200) AS h)
INSERT INTO node_traffic_hourly (node_id, hour_start, upload_bytes, download_bytes, billed_bytes, updated_at)
SELECT nds.id, hrs.hr, 1000000, 9000000, 10000000, hrs.hr
FROM nds CROSS JOIN hrs;

-- 1,000,000 node_user_traffic_hourly (500 nodes x 2000 subs/hours)
WITH nds AS (SELECT id, row_number() OVER (ORDER BY node_no) AS rn FROM nodes WHERE name LIKE 'perf-node-%'),
     subs AS (SELECT id, row_number() OVER (ORDER BY node_uid) AS rn FROM subscriptions LIMIT 50000),
     base AS (SELECT date_trunc('hour', now()) AS h0)
INSERT INTO node_user_traffic_hourly (hour_start, node_id, subscription_id, upload_bytes, download_bytes, billed_bytes, updated_at)
SELECT (SELECT h0 FROM base) - (((g - 1) / 50000) * interval '1 hour'),
       nds.id,
       subs.id,
       100000, 900000, 1000000, now()
FROM generate_series(1, 1000000) AS g
JOIN nds ON nds.rn = 1 + ((g - 1) % 500)
JOIN subs ON subs.rn = 1 + ((g - 1) % 50000);

-- 300,000 subscription_fetch_log
WITH creds AS (SELECT id, subscription_id, row_number() OVER (ORDER BY created_at, id) AS rn FROM subscription_credentials)
INSERT INTO subscription_fetch_log (id, credential_id, subscription_id, fetched_at, ua_family, result, format, node_count, bytes_sent)
SELECT gen_random_uuid(),
       c.id, c.subscription_id,
       now() - (g % 720) * interval '1 hour',
       'mihomo', 'ok', 'clash', 50, 18000
FROM generate_series(1, 300000) AS g
JOIN creds c ON c.rn = 1 + ((g - 1) % 50000);

COMMIT;
ANALYZE;

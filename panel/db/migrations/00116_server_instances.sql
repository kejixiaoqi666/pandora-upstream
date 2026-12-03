-- +goose Up
-- 一台服务器可以有多台真实机器（实例）同时接入：同一份配置、同一个服务器，实例各有自己的证书与会话。
--
-- 锁与耗时：改 server_identities（行数 = 服务器数 × 历史签发次数，通常几百行）与 bootstrap_tokens，
--   ACCESS EXCLUSIVE 只在 ALTER / 建索引的瞬间，和行数成正比，量级可忽略；lock_timeout 5 秒拿不到锁就失败。
-- 预检：select count(*) from server_identities; 并确认没有正在进行的接入（令牌 20 分钟内有效，避开签发窗口再上）。
-- 失败回滚：整个迁移在一个事务里，失败即全部回滚；重试前不需要手工清理。
SET LOCAL lock_timeout = '5s';

CREATE TABLE server_instances (
  id                uuid PRIMARY KEY DEFAULT uuidv7(),
  server_id         uuid NOT NULL REFERENCES servers(id) ON DELETE RESTRICT,
  -- 接入时的对端地址（TCP 源地址）；只给后台列表区分机器用
  remote_ip         inet,
  hostname          text,
  os_name           text,
  architecture      text,
  agent_version     text,
  binary_sha256     text CHECK (binary_sha256 ~ '^[0-9a-f]{64}$'),
  last_heartbeat_at timestamptz,
  created_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX server_instances_server_idx ON server_instances (server_id, created_at);

-- 已有身份的服务器各补一个实例，实例 id 就取服务器 id（存量服务器只有这一台机器）
INSERT INTO server_instances (id, server_id, hostname, os_name, architecture, agent_version, binary_sha256, last_heartbeat_at, created_at)
SELECT s.id, s.id, s.hostname, s.os_name, s.architecture, s.agent_version, s.binary_sha256, s.last_heartbeat_at, s.created_at
  FROM servers s
 WHERE EXISTS (SELECT 1 FROM server_identities i WHERE i.server_id = s.id);

ALTER TABLE server_identities ADD COLUMN instance_id uuid;
-- 守卫触发器连「状态不变的 UPDATE」也拒，回填时先停它，回填完立刻恢复
ALTER TABLE server_identities DISABLE TRIGGER server_identities_guard;
UPDATE server_identities SET instance_id = server_id;
ALTER TABLE server_identities ENABLE TRIGGER server_identities_guard;
ALTER TABLE server_identities ALTER COLUMN instance_id SET NOT NULL;
ALTER TABLE server_identities
  ADD CONSTRAINT server_identities_instance_fkey FOREIGN KEY (instance_id) REFERENCES server_instances(id) ON DELETE RESTRICT;

-- 每台机器（实例）至多一份有效身份、一份待生效身份；同一服务器可以有多个实例
DROP INDEX server_identities_active_key;
DROP INDEX server_identities_pending_key;
CREATE UNIQUE INDEX server_identities_active_key ON server_identities (server_id, instance_id) WHERE status = 'active';
CREATE UNIQUE INDEX server_identities_pending_key ON server_identities (server_id, instance_id) WHERE status = 'pending';

-- 认证材料守卫：与 00020 相同，另加 instance_id 签发后不可改
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION server_identities_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    RAISE EXCEPTION 'server_identities 不允许删除' USING ERRCODE = 'restrict_violation';
  END IF;
  IF (NEW.id, NEW.server_id, NEW.instance_id, NEW.seq, NEW.cert_serial, NEW.spki_sha256, NEW.cert_pem,
      NEW.source, NEW.enroll_token_id, NEW.enroll_request_id, NEW.issued_at, NEW.expires_at, NEW.created_at)
     IS DISTINCT FROM
     (OLD.id, OLD.server_id, OLD.instance_id, OLD.seq, OLD.cert_serial, OLD.spki_sha256, OLD.cert_pem,
      OLD.source, OLD.enroll_token_id, OLD.enroll_request_id, OLD.issued_at, OLD.expires_at, OLD.created_at) THEN
    RAISE EXCEPTION 'server_identities 的认证材料不可改' USING ERRCODE = 'restrict_violation';
  END IF;
  IF NEW.activated_at IS DISTINCT FROM OLD.activated_at
     AND NOT (OLD.activated_at IS NULL AND OLD.status = 'pending' AND NEW.status = 'active') THEN
    RAISE EXCEPTION 'server_identities.activated_at 只在 pending → active 时写一次'
      USING ERRCODE = 'restrict_violation';
  END IF;
  IF NOT ((OLD.status = 'active' AND NEW.status IN ('superseded', 'revoked'))
          OR (OLD.status = 'pending' AND NEW.status IN ('active', 'superseded', 'revoked'))) THEN
    RAISE EXCEPTION 'server_identities 状态只能 active → superseded / revoked、pending → active / superseded / revoked（%→%）',
      OLD.status, NEW.status
      USING ERRCODE = 'restrict_violation';
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- 接入令牌的模式：join = false 是重新接入（取代这台服务器全部旧身份，与以前一致），true 是「加一台机器」（不动已有身份）
ALTER TABLE bootstrap_tokens ADD COLUMN join_instance boolean NOT NULL DEFAULT false;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION bootstrap_tokens_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    -- （00037）没用过、过期或作废满 30 天的令牌放行；其余照旧拒绝
    IF OLD.used_at IS NULL
       AND (OLD.expires_at < now() - interval '30 days'
            OR OLD.voided_at < now() - interval '30 days') THEN
      RETURN OLD;
    END IF;
    RAISE EXCEPTION 'bootstrap_tokens 只允许删除过期或作废满 30 天的未用令牌' USING ERRCODE = 'restrict_violation';
  END IF;
  IF (NEW.id, NEW.server_id, NEW.token_sha256, NEW.expires_at, NEW.created_at, NEW.join_instance)
     IS DISTINCT FROM
     (OLD.id, OLD.server_id, OLD.token_sha256, OLD.expires_at, OLD.created_at, OLD.join_instance) THEN
    RAISE EXCEPTION 'bootstrap_tokens 的认证材料不可改' USING ERRCODE = 'restrict_violation';
  END IF;
  IF NEW.issued_by IS DISTINCT FROM OLD.issued_by
     AND NOT (OLD.issued_by IS NOT NULL AND NEW.issued_by IS NULL) THEN
    RAISE EXCEPTION 'bootstrap_tokens.issued_by 只允许不变或从非空变成 NULL' USING ERRCODE = 'restrict_violation';
  END IF;
  IF (NEW.used_at, NEW.used_request_id) IS DISTINCT FROM (OLD.used_at, OLD.used_request_id) THEN
    IF OLD.used_at IS NOT NULL THEN
      RAISE EXCEPTION 'bootstrap_tokens.used_at 只能从未用写一次' USING ERRCODE = 'restrict_violation';
    END IF;
  END IF;
  IF NEW.voided_at IS DISTINCT FROM OLD.voided_at THEN
    IF OLD.voided_at IS NOT NULL THEN
      RAISE EXCEPTION 'bootstrap_tokens.voided_at 只能写一次' USING ERRCODE = 'restrict_violation';
    END IF;
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
-- bootstrap_tokens_guard 在 00037 版上加了 join_instance，Down 还原成 00037 版（不是 00020 版）。
-- 不可完全逆：回到「每台服务器至多一份有效身份」前，同一服务器多出来的实例身份只能作废（置 superseded），
-- 多机接入的服务器退回后只剩最近接入的那台能连；实例表与令牌模式随表、列一起删。

-- 每台服务器只留最近一份有效身份与最近一份待生效身份，其余置 superseded。
-- 守卫的停与开和 Up 回填同一做法：都在本迁移的事务里，紧接着 ENABLE 恢复，失败整笔回滚，守卫不会停在关的状态；
-- 随后再把守卫函数换回 00037 版（不认 instance_id），最后才删 instance_id 列。
ALTER TABLE server_identities DISABLE TRIGGER server_identities_guard;
UPDATE server_identities i SET status = 'superseded', superseded_at = now()
 WHERE i.status IN ('active', 'pending')
   AND i.id <> (SELECT x.id FROM server_identities x
                 WHERE x.server_id = i.server_id AND x.status = i.status
                 ORDER BY x.issued_at DESC, x.seq DESC LIMIT 1);
ALTER TABLE server_identities ENABLE TRIGGER server_identities_guard;

DROP INDEX server_identities_active_key;
DROP INDEX server_identities_pending_key;
CREATE UNIQUE INDEX server_identities_active_key ON server_identities (server_id) WHERE status = 'active';
CREATE UNIQUE INDEX server_identities_pending_key ON server_identities (server_id) WHERE status = 'pending';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION server_identities_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    RAISE EXCEPTION 'server_identities 不允许删除' USING ERRCODE = 'restrict_violation';
  END IF;
  IF (NEW.id, NEW.server_id, NEW.seq, NEW.cert_serial, NEW.spki_sha256, NEW.cert_pem,
      NEW.source, NEW.enroll_token_id, NEW.enroll_request_id, NEW.issued_at, NEW.expires_at, NEW.created_at)
     IS DISTINCT FROM
     (OLD.id, OLD.server_id, OLD.seq, OLD.cert_serial, OLD.spki_sha256, OLD.cert_pem,
      OLD.source, OLD.enroll_token_id, OLD.enroll_request_id, OLD.issued_at, OLD.expires_at, OLD.created_at) THEN
    RAISE EXCEPTION 'server_identities 的认证材料不可改' USING ERRCODE = 'restrict_violation';
  END IF;
  IF NEW.activated_at IS DISTINCT FROM OLD.activated_at
     AND NOT (OLD.activated_at IS NULL AND OLD.status = 'pending' AND NEW.status = 'active') THEN
    RAISE EXCEPTION 'server_identities.activated_at 只在 pending → active 时写一次'
      USING ERRCODE = 'restrict_violation';
  END IF;
  IF NOT ((OLD.status = 'active' AND NEW.status IN ('superseded', 'revoked'))
          OR (OLD.status = 'pending' AND NEW.status IN ('active', 'superseded', 'revoked'))) THEN
    RAISE EXCEPTION 'server_identities 状态只能 active → superseded / revoked、pending → active / superseded / revoked（%→%）',
      OLD.status, NEW.status
      USING ERRCODE = 'restrict_violation';
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

ALTER TABLE server_identities DROP CONSTRAINT server_identities_instance_fkey;
ALTER TABLE server_identities DROP COLUMN instance_id;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION bootstrap_tokens_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    -- （00037）没用过、过期或作废满 30 天的令牌放行；其余照旧拒绝
    IF OLD.used_at IS NULL
       AND (OLD.expires_at < now() - interval '30 days'
            OR OLD.voided_at < now() - interval '30 days') THEN
      RETURN OLD;
    END IF;
    RAISE EXCEPTION 'bootstrap_tokens 只允许删除过期或作废满 30 天的未用令牌' USING ERRCODE = 'restrict_violation';
  END IF;
  IF (NEW.id, NEW.server_id, NEW.token_sha256, NEW.expires_at, NEW.created_at)
     IS DISTINCT FROM
     (OLD.id, OLD.server_id, OLD.token_sha256, OLD.expires_at, OLD.created_at) THEN
    RAISE EXCEPTION 'bootstrap_tokens 的认证材料不可改' USING ERRCODE = 'restrict_violation';
  END IF;
  IF NEW.issued_by IS DISTINCT FROM OLD.issued_by
     AND NOT (OLD.issued_by IS NOT NULL AND NEW.issued_by IS NULL) THEN
    RAISE EXCEPTION 'bootstrap_tokens.issued_by 只允许不变或从非空变成 NULL' USING ERRCODE = 'restrict_violation';
  END IF;
  IF (NEW.used_at, NEW.used_request_id) IS DISTINCT FROM (OLD.used_at, OLD.used_request_id) THEN
    IF OLD.used_at IS NOT NULL THEN
      RAISE EXCEPTION 'bootstrap_tokens.used_at 只能从未用写一次' USING ERRCODE = 'restrict_violation';
    END IF;
  END IF;
  IF NEW.voided_at IS DISTINCT FROM OLD.voided_at THEN
    IF OLD.voided_at IS NOT NULL THEN
      RAISE EXCEPTION 'bootstrap_tokens.voided_at 只能写一次' USING ERRCODE = 'restrict_violation';
    END IF;
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

ALTER TABLE bootstrap_tokens DROP COLUMN join_instance;

DROP TABLE server_instances;

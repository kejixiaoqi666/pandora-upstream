-- +goose Up
-- node 模块：面板下发给节点的防御规则（docs/node-defense/DESIGN.md 第 4、5 节，特性 DEF-401～406）。
--   node_defense_signing_key  单行：规则包的 Ed25519 签名密钥。私钥用主密钥封存（AES-GCM），公钥与 key_id 明文；
--                             节点在第一次收到时钉住公钥，之后只认这把。
--   node_defense_rules        L4（临时丢弃）与 L5（长期封禁）规则。来源 manual（管理员）/ auto（决策引擎）；
--                             状态 pending（自动提议的 L5，等人确认）/ active / revoked / expired。
--                             每条规则必带到期时间：L4 最长 24 小时，L5 最长 30 天，没有永久规则（I6）。
--   node_defense_policies     策略预置（现在只有 cn_datacenter：国内机房 ASN）：off / monitor / enforce。
--   node_defense_bundle       单行：最近一次编译并签名的规则包（节点连上就发这一份），seq 单调递增。
--   node_defense_status       加上节点回报的规则状态（已应用的规则包序号、有效规则数、被拒收次数、断路器触发次数、丢弃与「本来会丢」计数）。
-- IPv4 规则前缀至少 /16，IPv6 至少 /32：规则是针对来源的，宽网段只能走策略（由 ASN 数据编译，且避开豁免）。
--
-- 锁与耗时：只建新表，给 node_defense_status 加带默认值的列（常量默认值，不重写表）；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_defense_signing_key (
  id             boolean PRIMARY KEY DEFAULT true CHECK (id),
  key_id         text NOT NULL CHECK (char_length(key_id) = 16),
  public_key     bytea NOT NULL CHECK (octet_length(public_key) = 32),
  private_sealed bytea NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE node_defense_rules (
  id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  prefix       cidr NOT NULL,
  level        smallint NOT NULL CHECK (level IN (4, 5)),
  reason       smallint NOT NULL CHECK (reason BETWEEN 1 AND 255),
  origin       text NOT NULL CHECK (origin IN ('manual', 'auto')),
  status       text NOT NULL CHECK (status IN ('pending', 'active', 'revoked', 'expired')),
  note         text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  evidence     jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(evidence) = 'array'),
  strikes      integer NOT NULL DEFAULT 1 CHECK (strikes >= 1),
  ttl_seconds  integer NOT NULL CHECK (ttl_seconds BETWEEN 60 AND 2592000),
  created_by   uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at   timestamptz NOT NULL,
  -- 待确认的提议到期时间是提议自己的有效期（7 天）；生效后是 activated_at + ttl_seconds。
  expires_at   timestamptz NOT NULL,
  activated_at timestamptz,
  confirmed_by uuid REFERENCES users(id) ON DELETE SET NULL,
  confirmed_at timestamptz,
  revoked_by   uuid REFERENCES users(id) ON DELETE SET NULL,
  revoked_at   timestamptz,
  CONSTRAINT node_defense_rules_width CHECK (
    (family(prefix) = 4 AND masklen(prefix) >= 16) OR (family(prefix) = 6 AND masklen(prefix) >= 32)),
  CONSTRAINT node_defense_rules_l4_ttl CHECK (level <> 4 OR ttl_seconds <= 86400),
  CONSTRAINT node_defense_rules_active_start CHECK (status <> 'active' OR activated_at IS NOT NULL),
  CONSTRAINT node_defense_rules_expiry CHECK (expires_at > created_at)
);
-- 同一前缀同一级别同时只能有一条在途（待确认或生效）的规则。
CREATE UNIQUE INDEX node_defense_rules_live_uidx ON node_defense_rules (prefix, level) WHERE status IN ('pending', 'active');
CREATE INDEX node_defense_rules_status_idx ON node_defense_rules (status, expires_at);

CREATE TABLE node_defense_policies (
  key        text PRIMARY KEY CHECK (key IN ('cn_datacenter')),
  mode       text NOT NULL CHECK (mode IN ('off', 'monitor', 'enforce')),
  revision   bigint NOT NULL DEFAULT 1,
  note       text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  updated_at timestamptz NOT NULL DEFAULT now(),
  updated_by uuid REFERENCES users(id) ON DELETE SET NULL
);
INSERT INTO node_defense_policies (key, mode) VALUES ('cn_datacenter', 'monitor');

CREATE TABLE node_defense_bundle (
  id            boolean PRIMARY KEY DEFAULT true CHECK (id),
  seq           bigint NOT NULL CHECK (seq >= 1),
  content_hash  bytea NOT NULL,
  bundle        bytea NOT NULL,
  signature     bytea NOT NULL,
  key_id        text NOT NULL,
  issued_at     timestamptz NOT NULL,
  rule_count    integer NOT NULL DEFAULT 0,
  manual_count  integer NOT NULL DEFAULT 0,
  auto_count    integer NOT NULL DEFAULT 0,
  policy_count  integer NOT NULL DEFAULT 0,
  skipped_count integer NOT NULL DEFAULT 0,
  policy_mode   text NOT NULL DEFAULT 'off',
  notes         jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(notes) = 'array')
);

ALTER TABLE node_defense_status
  ADD COLUMN rules_seq         bigint NOT NULL DEFAULT 0,
  ADD COLUMN rules_active      integer NOT NULL DEFAULT 0,
  ADD COLUMN rules_rejected    bigint NOT NULL DEFAULT 0,
  ADD COLUMN breaker_trips     bigint NOT NULL DEFAULT 0,
  ADD COLUMN rule_drops        bigint NOT NULL DEFAULT 0,
  ADD COLUMN would_rule_drop   bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE node_defense_status
  DROP COLUMN would_rule_drop,
  DROP COLUMN rule_drops,
  DROP COLUMN breaker_trips,
  DROP COLUMN rules_rejected,
  DROP COLUMN rules_active,
  DROP COLUMN rules_seq;
DROP TABLE node_defense_bundle;
DROP TABLE node_defense_policies;
DROP TABLE node_defense_rules;
DROP TABLE node_defense_signing_key;

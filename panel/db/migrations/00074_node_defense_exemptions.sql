-- +goose Up
-- node 模块：防御层的误判回放与基础设施豁免（docs/node-defense/DESIGN.md 第 3 节，特性 DEF-305、DEF-306）。
--   node_defense_auth_sources   认证成功过的「机房 / 扫描器类」来源：节点在线上报里的来源地址经 ASN 归类后，只有归为机房或扫描器的
--                               才记一行（住宅、移动、运营商、未识别的来源地址一律不存）。用途两个：回放「国内机房策略会误伤谁」，
--                               以及「机房来源但认证成功过」的自学习豁免（最近 7 天内成功过的自动豁免，不续期就过期）。
--                               只有来源地址与归类，不带用户、订阅或节点标识。保留 30 天（按 last_seen）。
--   node_defense_observation    单行：开始记录认证来源的时间。回放要观察满 30 天才算数据足够。
--   node_defense_exemptions     人工豁免名单：面板管理员登记的网段（自家中转、探针、合作机房等），可带到期时间。
--                               自家服务器的公网地址不入表，由 servers 表实时推导。
-- IPv4 存 /32 地址，IPv6 存 /64 前缀地址（与设备键、防御上报同口径）。
--
-- 锁与耗时：只建新表和索引，不碰已有表；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE node_defense_auth_sources (
  source     inet PRIMARY KEY,
  kind       text NOT NULL CHECK (kind IN ('datacenter', 'scanner')),
  confidence text NOT NULL CHECK (confidence IN ('high', 'medium', 'low')),
  domestic   boolean NOT NULL,
  asn        bigint NOT NULL DEFAULT 0 CHECK (asn >= 0),
  as_name    text NOT NULL DEFAULT '' CHECK (char_length(as_name) <= 200),
  country    text NOT NULL DEFAULT '' CHECK (char_length(country) <= 2),
  first_seen timestamptz NOT NULL,
  last_seen  timestamptz NOT NULL,
  hits       bigint NOT NULL DEFAULT 1 CHECK (hits >= 1)
);
CREATE INDEX node_defense_auth_sources_last_seen_idx ON node_defense_auth_sources (last_seen);

CREATE TABLE node_defense_observation (
  id         boolean PRIMARY KEY DEFAULT true CHECK (id),
  started_at timestamptz NOT NULL
);

CREATE TABLE node_defense_exemptions (
  id         uuid PRIMARY KEY,
  prefix     cidr NOT NULL UNIQUE,
  note       text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  created_by uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz,
  -- 太宽的网段等于关掉策略：IPv4 至少 /16，IPv6 至少 /48。
  CONSTRAINT node_defense_exemptions_width CHECK (
    (family(prefix) = 4 AND masklen(prefix) >= 16) OR (family(prefix) = 6 AND masklen(prefix) >= 48))
);
CREATE INDEX node_defense_exemptions_expires_idx ON node_defense_exemptions (expires_at) WHERE expires_at IS NOT NULL;

-- +goose Down
DROP TABLE node_defense_exemptions;
DROP TABLE node_defense_observation;
DROP TABLE node_defense_auth_sources;

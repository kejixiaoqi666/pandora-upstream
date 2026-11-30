-- +goose Up
-- 入口链式组（2026-11-18 用户定）：一个入口节点、一个端口，下挂多个落地；订阅里一个落地一条线路，
-- 每条线路用（用户、组、编号）派生出的独立凭据，入口节点认到哪份凭据就走哪个落地的链路出站。
-- 全部属 node 模块，只有 node 的 repo 读写。
--
-- servers.role：landing（缺省，落地）、entry（入口，手动选上才是）、exit（出口，链上中间跳）。
-- chain_groups：一个入口节点一组（entry_node_id 唯一）；next_code 是下一个成员编号，只增不回收，
--   删除成员后旧订阅里的编号不会指到别的落地；link_protocol 是入口到落地的链路协议（ss2022 / reality）。
-- chain_members：组内一个落地一行，不占入口端口，也不是 nodes 行（同机端口门禁 nodes_listen_claim_key 不许同端口两个节点）；
--   code 组内唯一、与排序无关；link_node_id / link_port 是落地服务器上的内部链路节点与端口（自动分配，从 211 起避开占用）；
--   traffic_rate_factor 是成员倍率，在入口节点倍率之上再乘。
-- chain_member_usage_hourly：成员用量小时汇总，只作记录；用户扣量仍只按入口节点记（路径不变）。
--
-- 锁与耗时：servers 加一列常量缺省 + CHECK，整表扫一遍，servers 是后台手工维护的小表，毫秒级；三张新表建在空表上。
--   预检：SELECT count(*) FROM servers;
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，换低峰重试。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

ALTER TABLE servers
  ADD COLUMN role text NOT NULL DEFAULT 'landing' CHECK (role IN ('landing', 'entry', 'exit'));

CREATE TABLE chain_groups (
  id            uuid PRIMARY KEY DEFAULT uuidv7(),
  name          text NOT NULL CHECK (btrim(name) <> '' AND char_length(name) <= 64),
  entry_node_id uuid NOT NULL REFERENCES nodes(id),
  link_protocol text NOT NULL DEFAULT 'ss2022' CHECK (link_protocol IN ('ss2022', 'reality')),
  next_code     integer NOT NULL DEFAULT 1 CHECK (next_code >= 1),
  enabled       boolean NOT NULL DEFAULT true,
  row_version   bigint NOT NULL DEFAULT 1 CHECK (row_version > 0),
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX chain_groups_entry_key ON chain_groups (entry_node_id);
CREATE UNIQUE INDEX chain_groups_name_key ON chain_groups (name);

CREATE TABLE chain_members (
  id                  uuid PRIMARY KEY DEFAULT uuidv7(),
  group_id            uuid NOT NULL REFERENCES chain_groups(id) ON DELETE CASCADE,
  code                integer NOT NULL CHECK (code >= 1),
  landing_node_id     uuid NOT NULL REFERENCES nodes(id),
  link_node_id        uuid REFERENCES nodes(id),
  link_port           integer CHECK (link_port BETWEEN 1 AND 65535),
  -- 订阅里给用户看的名字；空则用落地节点的名字
  name                text CHECK (name IS NULL OR (btrim(name) <> '' AND char_length(name) <= 64)),
  traffic_rate_factor numeric(6,2) NOT NULL DEFAULT 1.00 CHECK (traffic_rate_factor >= 0),
  enabled             boolean NOT NULL DEFAULT true,
  sort_order          integer NOT NULL DEFAULT 0,
  row_version         bigint NOT NULL DEFAULT 1 CHECK (row_version > 0),
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT chain_members_link_shape CHECK ((link_node_id IS NULL) = (link_port IS NULL))
);

CREATE UNIQUE INDEX chain_members_code_key ON chain_members (group_id, code);
CREATE UNIQUE INDEX chain_members_landing_key ON chain_members (group_id, landing_node_id);
CREATE INDEX chain_members_group_idx ON chain_members (group_id, sort_order, code);
CREATE INDEX chain_members_landing_idx ON chain_members (landing_node_id);

CREATE TABLE chain_member_usage_hourly (
  group_id    uuid NOT NULL,
  member_code integer NOT NULL CHECK (member_code >= 1),
  hour        timestamptz NOT NULL,
  upload      bigint NOT NULL DEFAULT 0 CHECK (upload >= 0),
  download    bigint NOT NULL DEFAULT 0 CHECK (download >= 0),
  PRIMARY KEY (group_id, member_code, hour)
);

-- +goose Down

DROP TABLE chain_member_usage_hourly;
DROP TABLE chain_members;
DROP TABLE chain_groups;
ALTER TABLE servers DROP COLUMN role;

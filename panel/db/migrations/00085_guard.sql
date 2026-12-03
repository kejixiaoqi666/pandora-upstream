-- +goose Up
-- guard 模块（防御中心）：订阅拉取与网站入口的名单、模式设置、拦截事件与小时汇总。
-- 名单三类（IP 或网段、UA 子串、令牌哈希），allow 压过 deny；模式缺省 monitor（只记录、不拦），确认没有误伤再切 enforce。
-- 令牌只存 sha256，不存明文；事件是运行日志（不挂只追加触发器），由进程内任务按保留期分批清理。
--
-- 锁与耗时：只建新表，不动已有表。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_rules (
  id          uuid PRIMARY KEY DEFAULT uuidv7(),
  kind        text NOT NULL CHECK (kind IN ('ip', 'ua', 'token')),
  action      text NOT NULL CHECK (action IN ('deny', 'allow')),
  scope       text NOT NULL DEFAULT 'all' CHECK (scope IN ('subscription', 'site', 'all')),
  value       text NOT NULL CHECK (char_length(value) BETWEEN 1 AND 200),
  note        text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
  created_by  uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT guard_rules_unique UNIQUE (kind, action, scope, value)
);
CREATE INDEX guard_rules_kind_idx ON guard_rules (kind, created_at DESC);

-- 单行设置（id 恒为 1）
CREATE TABLE guard_settings (
  id                 smallint PRIMARY KEY CHECK (id = 1),
  mode               text NOT NULL DEFAULT 'monitor' CHECK (mode IN ('monitor', 'enforce')),
  -- 订阅拉取按来源 IP 每分钟的上限，0 = 不额外限（面板原有的按 IP、网段限流照旧）
  sub_ip_per_minute  integer NOT NULL DEFAULT 0 CHECK (sub_ip_per_minute BETWEEN 0 AND 100000),
  updated_by         uuid REFERENCES users(id) ON DELETE SET NULL,
  updated_at         timestamptz NOT NULL DEFAULT now()
);
INSERT INTO guard_settings (id) VALUES (1);

CREATE TABLE guard_events (
  id          uuid PRIMARY KEY DEFAULT uuidv7(),
  at          timestamptz NOT NULL DEFAULT now(),
  scope       text NOT NULL CHECK (scope IN ('subscription', 'site')),
  -- would_block = 监控模式下本应拦；blocked = 已拦
  verdict     text NOT NULL CHECK (verdict IN ('would_block', 'blocked')),
  reason      text NOT NULL,
  ip          text NOT NULL DEFAULT '',
  user_agent  text NOT NULL DEFAULT '',
  token_hash  text NOT NULL DEFAULT ''
);
CREATE INDEX guard_events_at_idx ON guard_events (at DESC);
CREATE INDEX guard_events_scope_idx ON guard_events (scope, at DESC);

-- 小时汇总：放行也计数，统计看板读它
CREATE TABLE guard_hourly (
  hour     timestamptz NOT NULL,
  scope    text NOT NULL CHECK (scope IN ('subscription', 'site')),
  verdict  text NOT NULL CHECK (verdict IN ('pass', 'would_block', 'blocked')),
  reason   text NOT NULL DEFAULT '',
  n        bigint NOT NULL CHECK (n >= 0),
  PRIMARY KEY (hour, scope, verdict, reason)
);

-- +goose Down
DROP TABLE guard_hourly;
DROP TABLE guard_events;
DROP TABLE guard_settings;
DROP TABLE guard_rules;

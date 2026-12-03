-- +goose Up
-- 后台告警中心（00126，用户 2026-11-10「按这个顺序做」，对照 SubSieve 的告警页）：
-- 节点防御、订阅防御、访问记录健康、数据巡检四类告警以前只在配了 Telegram 管理员群组时才排一条群消息，
-- 没配群组就什么都不留。现在先落这张表（不管 Telegram 配没配），同一去重键再触发只加次数、更新最近时间，
-- 管理员在后台确认后不再算待处理。属主 notify。
--
-- 锁与耗时：只建新表与索引，不碰已有表。
-- 预检：无。失败回滚：整笔回滚，库保持 00123 状态，排查后重试。
SET LOCAL lock_timeout = '5s';
CREATE TABLE admin_alerts (
    id        uuid        PRIMARY KEY DEFAULT uuidv7(),
    source    text        NOT NULL CHECK (source IN ('node_defense', 'sub_defense', 'access', 'integrity')),
    severity  text        NOT NULL CHECK (severity IN ('info', 'warn', 'critical')),
    dedup_key text        NOT NULL UNIQUE CHECK (char_length(dedup_key) BETWEEN 1 AND 200),
    title     text        NOT NULL CHECK (char_length(title) BETWEEN 1 AND 120),
    server    text        NOT NULL DEFAULT '' CHECK (char_length(server) <= 80),
    detail    text        NOT NULL DEFAULT '' CHECK (char_length(detail) <= 300),
    advice    text        NOT NULL DEFAULT '' CHECK (char_length(advice) <= 300),
    hits      integer     NOT NULL DEFAULT 1 CHECK (hits >= 1),
    first_at  timestamptz NOT NULL DEFAULT now(),
    last_at   timestamptz NOT NULL DEFAULT now(),
    acked_at  timestamptz,
    CHECK (last_at >= first_at)
);

-- 工作台与告警页按「最近一次触发」倒序翻；待处理只看没确认的
CREATE INDEX admin_alerts_last_idx ON admin_alerts (last_at DESC);
CREATE INDEX admin_alerts_open_idx ON admin_alerts (last_at DESC) WHERE acked_at IS NULL;

-- +goose Down
DROP TABLE admin_alerts;

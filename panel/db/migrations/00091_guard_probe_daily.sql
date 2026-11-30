-- +goose Up
-- guard：探测路径日汇总。nginx 给面板域名写的访问日志特意不记路径（订阅令牌在路径里），
-- 看不到扫描器都在撞什么路径、用什么工具。这张表由面板自己记「没有匹配任何路由」的请求：
-- 路径先净化（令牌形状的段换成 ***、截断），按 日 × 净化后的路径 × 客户端类别 汇总次数与不同来源数。
-- 每天最多保留固定条数的新路径（防扫描器造随机路径撑大表，由 guard 服务控制），保留 30 天。
--
-- 锁与耗时：只建新表，不碰已有表，瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

CREATE TABLE guard_probe_daily (
  day      date NOT NULL,
  path     text NOT NULL CHECK (char_length(path) BETWEEN 1 AND 128),
  ua_class text NOT NULL CHECK (char_length(ua_class) BETWEEN 1 AND 32),
  hits     integer NOT NULL CHECK (hits > 0),
  sources  integer NOT NULL DEFAULT 0 CHECK (sources >= 0),
  first_at timestamptz NOT NULL,
  last_at  timestamptz NOT NULL CHECK (last_at >= first_at),
  PRIMARY KEY (day, path, ua_class)
);

-- +goose Down
DROP TABLE guard_probe_daily;

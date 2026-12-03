-- +goose Up
-- guard_settings 增加 site_require_ipv4（guard 模块，V-80 之后用户定的规则）：用户登录与登录后使用面板必须走 IPv4，IPv6 来源被拒。
-- 默认 false（升级不改变行为），上线后由管理员在「防护设置」里打开；随时可关。
--
-- 锁与耗时：guard_settings 只有一行；ADD COLUMN ... NOT NULL DEFAULT 常量是元数据改动，不重写表，瞬间完成。
--   lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE guard_settings ADD COLUMN site_require_ipv4 boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE guard_settings DROP COLUMN site_require_ipv4;

-- +goose Up
-- 内鬼组专用 SNI 模式（属 security 模块，guard_settings 唯一一行）：打开后内鬼组改拿真线路，每台 Reality 节点
-- server_names 里最后一个只发给内鬼组账号、别人不再拿到（subscription render.WithGroupSNI）；关着照旧给内鬼组假线路。
-- 缺省 false：升级后行为不变，站长准备好专用 SNI 后在后台「防御设置」一键打开。
--
-- 锁与耗时：ADD COLUMN 带常量缺省值在 PG 11+ 只改目录、不重写表；guard_settings 只有一行。拿 AccessExclusive 锁的时间
--   是毫秒级，lock_timeout 5 秒拿不到就失败、不排队挡读写。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE guard_settings ADD COLUMN insider_group_sni boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE guard_settings DROP COLUMN insider_group_sni;

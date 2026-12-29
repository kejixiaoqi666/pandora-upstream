-- +goose Up
-- 用户同意《安全使用协议》的时间（identity 模块，用户 12-29 要求注册后加一页同意协议）。
-- NULL = 还没同意：用户端进外框前先显示协议页，点「同意」后写入当前时间，之后不再显示。
-- 已有用户也是 NULL，下次打开用户端时同意一次；不回填，免得把没点过的人记成已同意。
--
-- 锁与耗时：加一列可空、无默认值，只改目录不重写表，毫秒级。失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- 回滚兼容：旧程序不读这一列，照常运行。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE users ADD COLUMN terms_accepted_at timestamptz;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE users DROP COLUMN terms_accepted_at;

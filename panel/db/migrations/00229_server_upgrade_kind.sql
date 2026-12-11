-- +goose Up
-- 节点经通道退回上一版（xiaobai 12-10 批准：只回这台机器上一次在线升级之前的那一版、限那次升级后 48 小时内）：
-- 退回任务与升级任务同表、同一套状态与对账（Hello 自报摘要等于 target_sha256 即成功），用 kind 区分。
-- revert 行的 target_version / target_sha256 是退回到的那一版（取自那次升级任务的 from_*），target_serial 记的是
-- 被退回的那次升级的 serial（旧版的 serial 面板不知道；这一列只用于显示，不参与判定）。
-- 上一个 Release 的程序不认这一列：它插的行取缺省 'upgrade'，读的时候不带这一列，只换程序的回滚照常可用。
--
-- 锁与耗时：加一列带常量默认值，PG 11+ 只改目录不重写表，毫秒级。失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE server_instance_upgrades
  ADD COLUMN kind text NOT NULL DEFAULT 'upgrade' CHECK (kind IN ('upgrade', 'revert'));

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

ALTER TABLE server_instance_upgrades DROP COLUMN kind;

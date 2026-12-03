-- +goose Up
-- access_daily 加 minutes（access 模块，V-71 分钟级时间线）：当天（UTC）哪几分钟有过这条连接，1440 位的位图。
-- 同一条（账号、来源、目标、端口）一天里重复的桶合并成一行，只留活跃分钟，不再另存逐桶明细；固定 180 字节。
-- 迁移前入账的旧行是全 0（没有分钟信息），页面退回只显示首末时间。
--
-- 锁与耗时：ADD COLUMN ... NOT NULL DEFAULT 用的是不变表达式，PG 18 只改元数据、不重写表，瞬间完成；
--   ACCESS EXCLUSIVE 只持有这一瞬间。lock_timeout 5s 拿不到锁就失败，不排队堵住节点上报入账。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE access_daily ADD COLUMN minutes bit(1440) NOT NULL DEFAULT repeat('0', 1440)::bit(1440);

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE access_daily DROP COLUMN minutes;

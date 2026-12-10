-- +goose Up
-- usage 模块：node_user_traffic_hourly 按订阅取一段时间的流量（UsageTraffic：后台用户画像、行为判定每 10 分钟逐个候选账号取 30 天）
-- 加 (subscription_id, hour_start) 索引。主键以 hour_start 开头，按订阅查只能把时间窗内的整张表扫一遍，
-- 生产上 125 万行时单条 210–2500 ms，是「slow sql」的主要来源（12-10 每小时报错分组）。
-- 锁：普通 CREATE INDEX 持 SHARE 锁，期间挡住这张表的写（读不挡），耗时与行数成正比。
-- 不用 CONCURRENTLY（百万行级的通则的例外）：升级脚本停服后才跑 migrate up，建索引时没有写入要等；
-- 普通建索引在事务里，失败整笔回滚，不留 INVALID 索引。开发机上 130 万行建约 1.2 秒。
--   预检：SELECT count(*) FROM node_user_traffic_hourly（保留 90 天、8 天后按日合并，行数随订阅数涨）。
--   到千万级、或改成不停服跑迁移时，改成 NO TRANSACTION 迁移用 CONCURRENTLY。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，重试即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

CREATE INDEX node_user_traffic_hourly_sub_idx ON node_user_traffic_hourly (subscription_id, hour_start);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

DROP INDEX IF EXISTS node_user_traffic_hourly_sub_idx;

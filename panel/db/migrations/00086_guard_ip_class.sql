-- +goose Up
-- guard：按来源网络性质判定。机房 / 云厂商、公开的扫描器两类，分类结果来自 node 模块已有的 IP 情报（ASN 表 + 厂商名单），
-- guard 不再另存一份云 IP 段。两个开关缺省关；监控模式下打开它们，命中只记「本应拦」，用来先看真实占比。
-- guard_events 加 detail：命中时写来源的 AS 名，后台事件表里看得出是哪家。
--
-- 锁与耗时：两张小表各加列（缺省值，不重写大表）。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE guard_settings
  ADD COLUMN block_datacenter boolean NOT NULL DEFAULT false,
  ADD COLUMN block_scanner    boolean NOT NULL DEFAULT false;

ALTER TABLE guard_events
  ADD COLUMN detail text NOT NULL DEFAULT '' CHECK (char_length(detail) <= 120);

-- +goose Down
ALTER TABLE guard_events DROP COLUMN detail;
ALTER TABLE guard_settings DROP COLUMN block_scanner, DROP COLUMN block_datacenter;

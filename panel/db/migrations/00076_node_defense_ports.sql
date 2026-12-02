-- +goose Up
-- node 模块：来源端口规律摘要（docs/node-defense/DESIGN.md 第 4、5 节，特性 DEF-308）。
-- 节点对每个桶只报三个计数：相邻两次失败连接的源端口比较了几对、其中几对相同、几对只大了 1～4。
-- 小时汇总里按小时累加，来源画像用它们判断「固定源端口」与「顺序递增源端口」的扫描器。
-- 只存计数，不存端口号本身；旧节点不报，三列保持默认 0（= 没有采样）。
--
-- 锁与耗时：给 node_defense_hourly 加带常量默认值的列（PostgreSQL 11 起不重写表）；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_defense_hourly
  ADD COLUMN port_pairs bigint NOT NULL DEFAULT 0 CHECK (port_pairs >= 0),
  ADD COLUMN port_same  bigint NOT NULL DEFAULT 0 CHECK (port_same >= 0),
  ADD COLUMN port_seq   bigint NOT NULL DEFAULT 0 CHECK (port_seq >= 0),
  ADD CONSTRAINT node_defense_hourly_ports_chk CHECK (port_same + port_seq <= port_pairs);

-- +goose Down
ALTER TABLE node_defense_hourly
  DROP CONSTRAINT node_defense_hourly_ports_chk,
  DROP COLUMN port_seq,
  DROP COLUMN port_same,
  DROP COLUMN port_pairs;

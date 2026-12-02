-- +goose Up
-- node 模块：防御开关的修改原因（DEF-701 的验收项「每次写操作都要重新认证并写原因」，docs/node-defense/DESIGN.md §5）。
-- 这一行原来只有 updated_by，没有地方存「为什么改」；审计里有 from/to，但审计是另一个模块的表，
-- 后台读开关时看不到原因。加一列记最近一次修改原因，与策略表的 note 同口径（必填，最多 200 字）。
--
-- 锁与耗时：单行表加一列带常量默认值（PostgreSQL 11 起不重写表）；瞬间完成。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE node_defense_settings
  ADD COLUMN note text NOT NULL DEFAULT '' CHECK (char_length(note) <= 200);

-- +goose Down
ALTER TABLE node_defense_settings
  DROP COLUMN note;

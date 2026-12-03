-- +goose Up
-- 链式组每个落地可勾选所选路由组里的规则（2026-12-01 用户定「组内规则可勾选，我们组里每一个落地都可以配置路由来保证单独解锁成功」）：
-- 成员上存「关掉的规则键」（规则键 = 出站名 + 规范化匹配条件的 sha256 前 16 位，见 node/service/chain_route_rules.go）。
-- 缺省空数组 = 所选路由组的全部规则都开，现有落地行为不变，无需回填。
--
-- 锁与耗时：chain_members 上 ACCESS EXCLUSIVE（加带常量缺省值的列只改目录，几十行级）。lock_timeout 5s 拿不到锁就失败、不排队堵住下发。
-- 预检：无需。
-- 失败回滚：单个事务，失败即全部回滚，重跑即可。
-- Down：删列；各落地关掉的规则丢失（恢复为全开）。
SET LOCAL lock_timeout = '5s';

ALTER TABLE chain_members
  ADD COLUMN route_rules_off text[] NOT NULL DEFAULT '{}';

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE chain_members DROP COLUMN route_rules_off;

-- +goose Up
-- nodes：节点级限速（用户 2026-11-21 定）：每个用户在该节点上的速度上限（kbps），空 = 不限（缺省，只有特殊节点才设）。
-- 层级：节点上限最高；用户生效值（订阅上管理员手改的覆盖，没有则用套餐版本）与它取较小者。
-- 经节点配置文档的 speed_limit_kbps 下发，节点端（pdnd）套用。
--
-- 锁与耗时：一次 ALTER TABLE ADD COLUMN（可空、无缺省）只改目录、不重写表，拿 ACCESS EXCLUSIVE 极短，与行数无关；
--   CHECK 约束对存量行恒真（新列全空），但验证要顺序扫描一遍 nodes（节点表为百行级，毫秒内）。
-- 预检：SELECT count(*) FROM nodes;（行数小，照此执行）。
-- 失败回滚：lock_timeout 5s 拿不到锁或任何一句失败，整个迁移事务回滚，库停在 00163、表结构不变。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE nodes
  ADD COLUMN speed_limit_kbps int,
  ADD CONSTRAINT nodes_speed_limit_range CHECK (
    speed_limit_kbps IS NULL OR speed_limit_kbps BETWEEN 1 AND 10000000
  );

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- 回滚会丢掉已设的节点限速（之后这些节点不再被限速）。先回滚代码再回滚迁移：旧代码不读这列，列在不在都能跑。
ALTER TABLE nodes
  DROP CONSTRAINT nodes_speed_limit_range,
  DROP COLUMN speed_limit_kbps;

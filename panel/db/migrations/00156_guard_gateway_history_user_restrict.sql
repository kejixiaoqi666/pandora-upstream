-- +goose Up
-- 网关历史指向用户的外键从 ON DELETE SET NULL 改为 RESTRICT（00155 不改，线上已跑）。
--   原因：该表挂语句级 deny_mutation()，外键 SET NULL 动作即使更新 0 行也会触发它，任何直接 DELETE FROM users 都被拒。
--   改后与其他只追加表指向 users 的写法一致：有历史行的用户不能直接删（回 23001），没有的照常可删；
--   注销是软删，purge_user_data 不删 users 行、且在 replica 模式先删历史行，不受影响。
-- 锁与耗时：guard_gateway_history 与 users 各拿 SHARE ROW EXCLUSIVE（挡写不挡读），重建外键校验扫全表，
--   与历史行数成正比（11-16 线上 2.7 万行，毫秒级）。
--   预检：无（现有行都已满足外键）。
--   失败回滚：整笔回滚，库停在 00155，外键仍是 SET NULL，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE guard_gateway_history
  DROP CONSTRAINT guard_gateway_history_user_id_fkey,
  ADD CONSTRAINT guard_gateway_history_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE RESTRICT;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE guard_gateway_history
  DROP CONSTRAINT guard_gateway_history_user_id_fkey,
  ADD CONSTRAINT guard_gateway_history_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE SET NULL;

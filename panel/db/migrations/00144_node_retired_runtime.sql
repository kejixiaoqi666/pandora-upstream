-- +goose Up
-- node 模块：已退役节点不再有运行状态（二次升级批 2）。
-- 11-12 体检：21 个 serving_status = 'retired' 的节点 runtime_status 仍是 running，后台显示「运行中」。
-- 原因是退役只改服务状态、不清运行状态，心跳也照写退役节点。代码已改为退役时清空、心跳跳过退役节点；
-- 这里先把存量收口，再用 CHECK 钉住「退役 ⇒ 运行状态为空」。
--
-- 锁与耗时：nodes 拿 ROW EXCLUSIVE（UPDATE）与 ACCESS EXCLUSIVE（ADD CONSTRAINT 校验全表），表是几百行级，瞬间完成；
--   期间心跳写 nodes 等锁。lock_timeout 5s 拿不到锁就失败，不排队。
-- 预检：SELECT count(*) FROM nodes WHERE serving_status = 'retired' AND runtime_status IS NOT NULL;
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

UPDATE nodes SET runtime_status = NULL, runtime_reason = NULL, runtime_reason_node_id = NULL, runtime_state_at = NULL
 WHERE serving_status = 'retired' AND runtime_status IS NOT NULL;

ALTER TABLE nodes ADD CONSTRAINT nodes_retired_runtime_shape
  CHECK (serving_status <> 'retired' OR runtime_status IS NULL);

-- +goose Down
-- 只去掉约束；清掉的运行状态是过期事实，不恢复。
SET LOCAL lock_timeout = '5s';
ALTER TABLE nodes DROP CONSTRAINT nodes_retired_runtime_shape;

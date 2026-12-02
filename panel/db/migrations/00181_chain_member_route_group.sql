-- +goose Up
-- 链式组的路由组挪到成员（落地）上（2026-12-01 用户定「给什么地区就用什么解锁出口，不在地区的默认不开路由」）：
-- 每个落地各选一个路由组或不选；组上只留路由总开关 route_enabled。删路由组时成员引用置空。
-- 现有数据：组选了路由组的，抄给它的全部成员（行为不变），再删组上的列。
--
-- 锁与耗时：chain_members、chain_groups 上 ACCESS EXCLUSIVE（加列只改目录；UPDATE 只碰成员表几十行；删列只改目录），
--   外键校验扫 chain_members（几十行级），route_groups 上 SHARE ROW EXCLUSIVE。lock_timeout 5s 拿不到锁就失败、不排队堵住下发。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
-- Down：组上加回列，取编号最小的、选了路由组的成员的组；各落地分别选的不同路由组会丢（只剩一个）。
SET LOCAL lock_timeout = '5s';

ALTER TABLE chain_members
  ADD COLUMN route_group_id uuid REFERENCES route_groups(id) ON DELETE SET NULL;

UPDATE chain_members cm SET route_group_id = g.route_group_id
  FROM chain_groups g
 WHERE cm.group_id = g.id AND g.route_group_id IS NOT NULL;

ALTER TABLE chain_groups DROP COLUMN route_group_id;

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE chain_groups
  ADD COLUMN route_group_id uuid REFERENCES route_groups(id) ON DELETE SET NULL;

UPDATE chain_groups g SET route_group_id = (
  SELECT cm.route_group_id FROM chain_members cm
   WHERE cm.group_id = g.id AND cm.route_group_id IS NOT NULL
   ORDER BY cm.code LIMIT 1);

ALTER TABLE chain_members DROP COLUMN route_group_id;

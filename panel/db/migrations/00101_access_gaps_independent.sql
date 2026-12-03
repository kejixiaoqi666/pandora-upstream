-- +goose Up
-- access_gaps 与 access_windows 脱钩：窗口登记只为幂等去重，保留 35 天；缺口说明要跟日汇总一样留 90 天
-- （否则 35～90 天前的日汇总看起来"完整"，其实当时记录不全）。原来的外键带 ON DELETE CASCADE，
-- 窗口一清理缺口就跟着没了，所以去掉外键；缺口自带 (服务器, 窗口起止, 原因) 主键，不依赖窗口行存在。
--
-- 锁与耗时：只删一个外键约束，瞬间完成；表很小（缺口只在记录不完整时才有）。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE access_gaps DROP CONSTRAINT IF EXISTS access_gaps_server_id_window_start_window_end_fkey;

-- +goose Down
-- 回退要重新加外键：先删掉窗口行已被清理的缺口（它们本来就会被级联删除），否则加外键会失败。不可恢复的只是这些缺口说明。
DELETE FROM access_gaps g
 WHERE NOT EXISTS (SELECT 1 FROM access_windows w
                    WHERE w.server_id = g.server_id AND w.window_start = g.window_start AND w.window_end = g.window_end);
ALTER TABLE access_gaps
  ADD CONSTRAINT access_gaps_server_id_window_start_window_end_fkey
  FOREIGN KEY (server_id, window_start, window_end) REFERENCES access_windows (server_id, window_start, window_end) ON DELETE CASCADE;

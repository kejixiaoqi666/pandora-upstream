-- +goose Up
-- 降级开关 node.geosite_fetch（属 settings）：分流「域名分类」（geosite）条件要的 v2fly 域名表下载。种为开启（协调线程 12-01 定「开关缺省开」）。
-- 开着时 worker 每 10 分钟看一次，只在有启用的规则用到域名分类时才去 GitHub 下载（node 的 RefreshGeoSite）；
-- 关掉（暂停）时定时任务不出网，已经下载的数据照常用。开关缺行按开启，种一行是为了能在后台切换。
--
-- 锁与耗时：feature_switches 只有十来行，INSERT 瞬间完成。
-- 预检：无需（code 唯一，已有同名行时 ON CONFLICT 不动它）。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

INSERT INTO feature_switches (code, enabled) VALUES ('node.geosite_fetch', true)
ON CONFLICT (code) DO NOTHING;

-- +goose Down
-- 上一版没有这个开关（缺行按开启，与种的值一致）；管理员改过的值随行删掉。
SET LOCAL lock_timeout = '5s';

DELETE FROM feature_switches WHERE code = 'node.geosite_fetch';

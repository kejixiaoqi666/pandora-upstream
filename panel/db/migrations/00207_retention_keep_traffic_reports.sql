-- +goose Up
-- 已在跑的库升级时，「流量上报留档」（settings 键 retention.traffic_reports_days）保持升级前的 31 天（协调线程 12-01 定，
-- 照「升级时在用的功能保持原样」）。属 settings 模块。
--
-- 00198 把 node_traffic_reports 的清理下限从 31 天改到 3 天，后台「设置 › 数据保留」这一项缺省 7 天。缺省值在代码里
-- （settings/service/retention.go 的 RetentionItems；settings 缺行就取它），库里不种。所以升级前留满 31 天的站，升级后
-- worker 第一次保留期清理（retention:node，每天 03:44 UTC）就会删掉 7～31 天前的上报：站长按 31 天做的删前归档、对账会落空。
--   判断「已在跑、有旧数据」：node_traffic_reports 里有 7 天前的上报（新装、或只跑了不到 7 天的库照旧取缺省 7 天）。
--   node_traffic_reports 属 usage 模块，这里只在迁移当下读一次有没有这样的行，不写、不建依赖（同 00188 的做法）。
--   只在这个键还没有行时写（管理员在后台存过这一组，这一项的值就在库里：不覆盖，ON CONFLICT DO NOTHING）。
--   值写 31：设置允许的上限，即升级前的保留期。updated_by 留空，Down 凭它认出这一行是本迁移种的。
--   以后站长可以在后台自己调低（下限 3 天）。
-- 迁移在升级的停服窗口里跑（install.sh / upgrade.sh 都是先停服务、migrate up、再起服务），服务起来之前就已生效，
--   赶在 worker 第一次清理之前。
--
-- 锁与耗时：EXISTS 读到第一行符合的就停，不扫全表。旧行多（要种的库）时计划器走顺序扫描、头几页就碰到
--   （朋友生产库约 145 万行，实测读 3 个页、约 2 毫秒）；旧行少或没有时走 node_traffic_reports_received_at_idx（00023），
--   只读索引一端。settings 只插一行（按 key 唯一约束），瞬间完成，不锁别的行。
-- 预检：SELECT min(received_at) FROM node_traffic_reports;（走同一个索引）早于 7 天前，升级后这一项就是 31。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

INSERT INTO settings (key, value)
SELECT 'retention.traffic_reports_days', '31'::jsonb
 WHERE EXISTS (SELECT 1 FROM node_traffic_reports WHERE received_at < now() - interval '7 days')
ON CONFLICT (key) DO NOTHING;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 只删本迁移种的那一行：值仍是 31、没有经后台改过（后台存设置一律写 updated_by）。管理员存过的值不动。
DELETE FROM settings
 WHERE key = 'retention.traffic_reports_days' AND value = '31'::jsonb AND updated_by IS NULL;

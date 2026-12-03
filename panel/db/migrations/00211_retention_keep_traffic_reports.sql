-- +goose Up
-- 已在跑的库升级时，「流量上报留档」（settings 键 retention.traffic_reports_days）保持升级前的 31 天（协调线程 12-01 定，
-- 照「升级时在用的功能保持原样」）。属 settings 模块。
--
-- 00200 把 node_traffic_reports 的清理下限从 31 天改到 3 天，后台「设置 › 数据保留」这一项缺省 7 天。缺省值在代码里
-- （settings/service/retention.go 的 RetentionItems；settings 缺行就取它），库里不种。所以升级前留满 31 天的站，升级后
-- worker 第一次保留期清理（retention:node，每天 03:44 UTC）就会删掉 7～31 天前的上报：站长按 31 天做的删前归档、对账会落空。
--   判断「已在跑、有旧数据」：node_traffic_reports 里有 7 天前的、没有问题的上报（invalid_count、unlisted_count 都是 0）。
--   有问题的上报不算：00200 起它们不管设置都至少留 31 天，已经跑着新程序的库里也会有 7 天前的这种行，拿它们算会把
--   本该取缺省 7 天的库误种成 31。新装、只跑了不到 7 天、或已在新程序下清过一轮的库照旧取缺省 7 天。
--   node_traffic_reports 属 usage 模块，这里只在迁移当下读一次有没有这样的行，不写、不建依赖（同 00190 的做法）。
--   只在这个键还没有行时写（ON CONFLICT DO NOTHING）：后台存这一组时只写和当前值不同的项（SetRetention），所以有行
--   就说明这一项曾以非缺省值存过，不覆盖。存过这一组、但这一项留着缺省 7 天的，库里没有这一行，照样种 31，与定下的
--   「站长没设过这一项」同一口径。
--   值写 31：设置允许的上限，即升级前的保留期。updated_by 留空，Down 凭它认出这一行是本迁移种的。
--   以后站长可以在后台自己调低（下限 3 天）。
-- 迁移在升级的停服窗口里跑（install.sh / upgrade.sh 都是先停服务、migrate up、再起服务），服务起来之前就已生效，
--   赶在 worker 第一次清理之前。
--
-- 锁与耗时：只对 node_traffic_reports 拿 AccessShare 锁（只读，不挡别的读写），settings 只插一行（按 key 唯一约束），
--   且是在服务都已停下的窗口里跑。EXISTS 读到第一行符合的就停。审查在约 150 万行的库上实测：有旧数据（要种的库）时
--   读 3 个页、约 0.17 毫秒；最坏是数据全在 7 天内、统计信息又过期，计划器走顺序扫描读完全表，约 187～281 毫秒（复审实测）。
--   两种都在下面的 statement_timeout 之内很远，耗时与表的行数成正比。
-- 预检（只读）：SELECT min(received_at) FROM node_traffic_reports WHERE invalid_count = 0 AND unlisted_count = 0;
--   早于 7 天前、且 settings 里没有 retention.traffic_reports_days 这一行，升级后这一项就是 31。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

INSERT INTO settings (key, value)
SELECT 'retention.traffic_reports_days', '31'::jsonb
 WHERE EXISTS (SELECT 1 FROM node_traffic_reports
                WHERE received_at < now() - interval '7 days' AND invalid_count = 0 AND unlisted_count = 0)
ON CONFLICT (key) DO NOTHING;

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

-- 只删本迁移种的那一行：值仍是 31、updated_by 为空。后台写设置一律经 Upsert 带上操作人（接口在 RequireAuth 之后，
-- updated_by 没有外键，删管理员也不会把它置空），所以管理员存过的值不动。
-- 边界：管理员打开设置页、原样再存一次（这一项还是种下的 31），SetRetention 判为没改、不写这一行，updated_by 仍为空，
-- Down 会删掉它。只有退回旧程序时才跑 Down，旧程序把这张表写死留 31 天、不读这一项，所以删掉无害。
DELETE FROM settings
 WHERE key = 'retention.traffic_reports_days' AND value = '31'::jsonb AND updated_by IS NULL;

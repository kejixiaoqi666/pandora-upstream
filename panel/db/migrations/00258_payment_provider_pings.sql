-- +goose Up
-- 支付渠道定时连通测试连续没连通的记录落库，重启后选渠道仍暂停已确认连不通的渠道。属 payment 模块（只有 payment 的 repo 读写）。
--
-- 原来只记在 serve 进程内存里：重启后要再连续没连通两次（约 6 分钟）才重新暂停，期间故障主收又成了用户的唯一选项。
-- 一行 = 一个最近一轮没连通的渠道：failures 是连续没连通的轮数，连通了、停收新单或删了就删掉这一行（渠道删除级联）。
-- 能由下一轮测试重新得出，核心备份只带结构（dbbackup.TelemetryTables）。
-- 锁与耗时：建一张空表，外键在 payment_providers（几行）上短暂拿 SHARE ROW EXCLUSIVE，毫秒级。
--   预检：无。
--   失败回滚：任一步失败（含 lock_timeout 超时）整笔回滚，库保持原样，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

CREATE TABLE payment_provider_pings (
  provider_id    uuid PRIMARY KEY REFERENCES payment_providers(id) ON DELETE CASCADE,
  failures       integer NOT NULL CHECK (failures >= 1),
  last_failed_at timestamptz NOT NULL
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '2min';

-- 只是可重新测出的状态，退回后由旧程序在内存里重新计数，不守卫。
DROP TABLE IF EXISTS payment_provider_pings;

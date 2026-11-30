-- +goose Up
-- guard：风险评分、蜜罐与网站防御。设置里加三档分数线（0 = 这一档不启用）与网站入口的三项（每分钟上限、两个按来源网络的开关）、两项告警阈值（每小时命中数、同一令牌不同来源 IP 数；0 = 不告警）；事件与小时汇总的结果多三种：
-- observe（分数到了观察线，只记录）、would_honeypot / honeypot（本应给假订阅 / 已给假订阅）。
--
-- 锁与耗时：两张小表，改约束与加列；表里只有运行日志，行数小。
-- 预检：无需。
-- 失败回滚：整个迁移一个事务，失败即全部回滚，重跑即可。
SET LOCAL lock_timeout = '5s';

ALTER TABLE guard_settings
  ADD COLUMN score_observe  integer NOT NULL DEFAULT 0 CHECK (score_observe  BETWEEN 0 AND 1000),
  ADD COLUMN score_honeypot integer NOT NULL DEFAULT 0 CHECK (score_honeypot BETWEEN 0 AND 1000),
  ADD COLUMN score_block    integer NOT NULL DEFAULT 0 CHECK (score_block    BETWEEN 0 AND 1000),
  ADD COLUMN site_ip_per_minute    integer NOT NULL DEFAULT 0 CHECK (site_ip_per_minute BETWEEN 0 AND 100000),
  ADD COLUMN site_block_datacenter boolean NOT NULL DEFAULT false,
  ADD COLUMN site_block_scanner    boolean NOT NULL DEFAULT false,
  ADD COLUMN alert_hits_per_hour   integer NOT NULL DEFAULT 0 CHECK (alert_hits_per_hour BETWEEN 0 AND 10000000),
  ADD COLUMN alert_leak_ips        integer NOT NULL DEFAULT 0 CHECK (alert_leak_ips BETWEEN 0 AND 1000);

ALTER TABLE guard_events DROP CONSTRAINT guard_events_verdict_check;
ALTER TABLE guard_events ADD CONSTRAINT guard_events_verdict_check
  CHECK (verdict IN ('would_block', 'blocked', 'observe', 'would_honeypot', 'honeypot'));

ALTER TABLE guard_hourly DROP CONSTRAINT guard_hourly_verdict_check;
ALTER TABLE guard_hourly ADD CONSTRAINT guard_hourly_verdict_check
  CHECK (verdict IN ('pass', 'would_block', 'blocked', 'observe', 'would_honeypot', 'honeypot'));

-- +goose Down
DELETE FROM guard_events WHERE verdict IN ('observe', 'would_honeypot', 'honeypot');
DELETE FROM guard_hourly WHERE verdict IN ('observe', 'would_honeypot', 'honeypot');
ALTER TABLE guard_hourly DROP CONSTRAINT guard_hourly_verdict_check;
ALTER TABLE guard_hourly ADD CONSTRAINT guard_hourly_verdict_check CHECK (verdict IN ('pass', 'would_block', 'blocked'));
ALTER TABLE guard_events DROP CONSTRAINT guard_events_verdict_check;
ALTER TABLE guard_events ADD CONSTRAINT guard_events_verdict_check CHECK (verdict IN ('would_block', 'blocked'));
ALTER TABLE guard_settings
  DROP COLUMN alert_leak_ips, DROP COLUMN alert_hits_per_hour,
  DROP COLUMN site_block_scanner, DROP COLUMN site_block_datacenter, DROP COLUMN site_ip_per_minute,
  DROP COLUMN score_block, DROP COLUMN score_honeypot, DROP COLUMN score_observe;

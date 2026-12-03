-- +goose Up
-- 告警中心加来源 payment：渠道退款通知没法自动处理时（找不到收款、已结清的单被退款、迟到款已转入余额后又退款、
-- 部分退款），payment 记一条进告警中心让管理员人工核对。
-- 锁与耗时：DROP/ADD CONSTRAINT 拿 admin_alerts 的 ACCESS EXCLUSIVE，ADD 要扫一遍全表核对；表按 180 天保留、只有告警行，毫秒级。
-- 预检：无（新 CHECK 是旧集合的超集，现有行都满足）。
-- 失败回滚：整个迁移一个事务，拿不到锁 5 秒后失败、库不变，重跑即可。
SET LOCAL lock_timeout = '5s';
ALTER TABLE admin_alerts DROP CONSTRAINT admin_alerts_source_check;
ALTER TABLE admin_alerts ADD CONSTRAINT admin_alerts_source_check
  CHECK (source IN ('node_defense', 'sub_defense', 'access', 'integrity', 'system', 'payment'));

-- +goose Down
-- 已有 source = 'payment' 的告警时拒绝回退（旧 CHECK 容不下它们），不替人删数据：
-- 要回退先由管理员确认这些告警可以丢，手工 DELETE FROM admin_alerts WHERE source = 'payment' 后再跑。
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM admin_alerts WHERE source = 'payment') THEN
    RAISE EXCEPTION 'admin_alerts 里还有 source = payment 的告警，回退前先确认并手工删除';
  END IF;
END
$$;
-- +goose StatementEnd
ALTER TABLE admin_alerts DROP CONSTRAINT admin_alerts_source_check;
ALTER TABLE admin_alerts ADD CONSTRAINT admin_alerts_source_check
  CHECK (source IN ('node_defense', 'sub_defense', 'access', 'integrity', 'system'));

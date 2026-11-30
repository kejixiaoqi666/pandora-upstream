-- +goose Up
-- 数据巡检「已确认」（用户 11-14「1234 直接做好」第 3 项：已知不用处理的巡检项不再反复报）。只有 report 读写：
--   管理员对一项正在报的检查点「已确认」，记下此刻的违例数（acked_count）与样例（acked_sample）。之后每轮巡检，
--   结果没超出确认时的范围（违例数不比它多、样例都在确认时的样例里）就算「已确认」：不进后台「要处理」、不发告警；
--   超出范围或回到 0，巡检自动清掉确认（下次再报要重新确认）。
-- 锁与耗时：integrity_checks 每项检查一行（十几行）；ADD COLUMN 带常量缺省只改目录，加 CHECK 扫十几行，ACCESS EXCLUSIVE 瞬间。
--   预检：无（只加列与约束，现有行都是未确认）。
--   失败回滚：整笔回滚，库停在 00153，重跑即可。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE integrity_checks
  ADD COLUMN acked_count bigint NOT NULL DEFAULT 0 CHECK (acked_count >= 0),
  ADD COLUMN acked_sample jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(acked_sample) = 'array'),
  ADD COLUMN acked_at timestamptz,
  -- 确认了才有确认数与时间；没确认时样例为空
  ADD CONSTRAINT integrity_checks_ack_shape CHECK (
    (acked_at IS NULL) = (acked_count = 0) AND (acked_at IS NOT NULL OR acked_sample = '[]'::jsonb)),
  -- 只有正在报的检查能是已确认（回到 0 时巡检清掉）
  ADD CONSTRAINT integrity_checks_ack_failing CHECK (acked_at IS NULL OR count > 0);

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

ALTER TABLE integrity_checks
  DROP CONSTRAINT integrity_checks_ack_failing,
  DROP CONSTRAINT integrity_checks_ack_shape,
  DROP COLUMN acked_at,
  DROP COLUMN acked_sample,
  DROP COLUMN acked_count;

-- +goose Up
-- 订阅加「永久」标记（00139）：永久订阅的期末落在远期哨兵（开通时 + 100 年），此前全靠「期末晚于现在 50 年」去猜，
-- 订阅套餐的永久用户（迁入时旧站没有到期时间的）和一次性套餐的永久没法分开识别。属主 subscription。
--
-- 设计：
--   - subscriptions.permanent boolean NOT NULL DEFAULT false；期末仍写哨兵（到期扫描、列表排序都不用改）。
--   - 回填：现有期末晚于周期起点 50 年的订阅标成永久。已核对：一次性「不限时」套餐，以及迁入时旧站没有到期时间的订阅套餐用户，
--     两类期末都是起点 + 100 年，没有别的来源会落在这个区间；后台改到期上限 10 年。
--   - CHECK：permanent 为真时期末必须晚于周期起点 50 年，使「永久」与哨兵不会各说各话；改到期、提前结束的写路径同时清掉这个标记。
--
-- 锁与耗时：加列（NOT NULL DEFAULT false，PG 11+ 只改目录）、回填 UPDATE 约千级行、加 CHECK 要 ACCESS EXCLUSIVE 并扫全表
--   （订阅数千行，秒内）。
-- 预检：SELECT count(*) FROM subscriptions WHERE current_period_end > current_period_start + interval '50 years';
--   （预期约 1000 级，等于回填后 permanent 为真的行数）。
-- 失败回滚：整笔回滚，库保持 00138 的状态；拿不到锁（5 秒）就排查长事务后重跑。
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';

ALTER TABLE subscriptions ADD COLUMN permanent boolean NOT NULL DEFAULT false;
UPDATE subscriptions SET permanent = true WHERE current_period_end > current_period_start + interval '50 years';
ALTER TABLE subscriptions ADD CONSTRAINT subscriptions_permanent_horizon
  CHECK (NOT permanent OR current_period_end > current_period_start + interval '50 years');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '1min';
-- 退回后「永久」仍由期末哨兵表示（旧代码按期末判断），丢掉的只是标记本身，没有数据损失。
ALTER TABLE subscriptions DROP CONSTRAINT subscriptions_permanent_horizon;
ALTER TABLE subscriptions DROP COLUMN permanent;
